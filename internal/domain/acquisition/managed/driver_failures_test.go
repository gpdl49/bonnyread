package managed

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/engine"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/drivers"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const matrixSecret = "synthetic-tracker-credential"

const matrixDefinition = `id: synthetic
name: Synthetic
type: public
links: [https://example.invalid/]
caps:
  modes:
    search: [q]
search:
  paths:
    - path: browse
      response: {type: json}
  rows: {selector: items}
  fields:
    title: {selector: title}
    download: {selector: link}
`

func TestTrackerDriverFailureClasses(t *testing.T) {
	cases := []struct {
		name, class, body string
		status            int
		payload           bool
	}{
		{name: "auth", class: "auth", status: 401},
		{name: "rate_limited", class: "rate_limited", status: 429},
		{name: "transient", class: "transient", status: 503},
		{name: "challenge_without_solver", class: "transient", status: 403, body: "<title>Just a moment</title>"},
		{name: "definition", class: "definition", status: 200, body: "{"},
		{name: "release_unavailable", class: "release_unavailable", status: 410, payload: true},
		{name: "payload_invalid", class: "definition", status: 200, body: "invalid", payload: true},
	}
	driverNames := []string{acquisition.Cardigann, acquisition.RSS}
	for _, driver := range drivers.All() {
		driverNames = append(driverNames, driver.ID)
	}
	for _, name := range driverNames {
		for _, tc := range cases {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v1/jackett/auth" {
						// AvistaZ-family clients authenticate before testing search.
						fmt.Fprintf(w, `{"token":%q,"expiry":3600}`, matrixSecret)
						return
					}
					w.Header().Set("Retry-After", "30")
					if tc.name == "challenge_without_solver" {
						w.Header().Set("Server", "cloudflare")
					}
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body+matrixSecret)
				}))
				defer srv.Close()
				err := driverFailure(t, name, srv, tc.payload)
				checkDriverFailure(t, err, tc.class)
				if tc.name == "payload_invalid" {
					var invalid *acquisition.ErrPayloadInvalid
					if !errors.As(err, &invalid) {
						t.Fatalf("wanted typed invalid payload, got %v", err)
					}
				}
				if tc.name == "rate_limited" {
					var backoff *acquisition.ErrBackoff
					if !errors.As(err, &backoff) || time.Until(backoff.Until) < 20*time.Second {
						t.Fatalf("wanted Retry-After in typed backoff, got %v", err)
					}
				}
			})
		}
	}

	t.Run("cardigann/needs_user", func(t *testing.T) {
		def, err := engine.Parse("synthetic.yml", []byte(matrixDefinition+"login: {method: cookie}\n"))
		if err != nil {
			t.Fatal(err)
		}
		base, _ := url.Parse("https://example.invalid/")
		client, err := engine.NewClient(def, base, nil, doerFunc(func(*http.Request) (*http.Response, error) {
			t.Error("the missing cookie must be detected before any request")
			return nil, errors.New("unexpected request")
		}))
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.Search(t.Context(), engine.Query{"t": {"search"}, "q": {"test"}})
		checkDriverFailure(t, cardigannError(err), "needs_user")
	})
}

func TestNativeDriverAPIErrorEnvelopes(t *testing.T) {
	for _, tc := range []struct{ driver, class, body string }{
		{"beyondhd", "auth", `{"status_code":0,"status_message":"Invalid API key"}`},
		{"beyondhd", "rate_limited", `{"status_code":0,"status_message":"Rate limit exceeded"}`},
		{"hdbits", "auth", `{"status":5,"message":"Auth failed"}`},
		{"hdbits", "rate_limited", `{"status":1,"message":"Too many requests"}`},
		{"broadcasthenet", "auth", `{"error":{"code":-32001,"message":"Invalid API key"}}`},
		{"broadcasthenet", "rate_limited", `{"error":{"code":-32002,"message":"Call limit reached"}}`},
		{"animebytes", "auth", `{"error":"Invalid passkey"}`},
		{"animebytes", "rate_limited", `{"error":"Rate limit exceeded"}`},
		{"filelist", "auth", `{"error":"Invalid passkey"}`},
		{"filelist", "rate_limited", `{"error":"Limit exceeded"}`},
	} {
		t.Run(tc.driver+"/"+tc.class, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			checkDriverFailure(t, driverFailure(t, tc.driver, srv, false), tc.class)
		})
	}
}

func checkDriverFailure(t *testing.T, err error, want string) {
	t.Helper()
	var classified *acquisition.RequestError
	if !errors.As(err, &classified) || classified.Class != want || strings.Contains(err.Error(), matrixSecret) {
		t.Fatalf("failure = %v, want class %s without credentials", err, want)
	}
}

func driverFailure(t *testing.T, name string, srv *httptest.Server, payload bool) error {
	t.Helper()
	ctx := t.Context()
	base, _ := url.Parse(srv.URL)
	link := srv.URL + "/payload"
	switch name {
	case acquisition.Cardigann:
		def, err := engine.Parse("synthetic.yml", []byte(matrixDefinition))
		if err != nil {
			t.Fatal(err)
		}
		client, err := engine.NewClient(def, base, nil, srv.Client())
		if err != nil {
			t.Fatal(err)
		}
		if payload {
			_, err := client.Download(ctx, link)
			return cardigannError(err)
		}
		_, err = client.Search(ctx, engine.Query{"t": {"search"}, "q": {"test"}})
		return cardigannError(err)
	case acquisition.RSS:
		client, err := newRSSIndexer(&ent.Indexer{BaseURL: srv.URL, Settings: map[string]string{
			"url": srv.URL + "/feed", "cookie": "session=" + matrixSecret,
		}}, nil, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseIdleConnections()
		if payload {
			_, err := client.FetchTorrent(ctx, link)
			return err
		}
		_, err = client.Query(ctx, acquisition.RecentQuery(nil), 0, 1)
		return err
	default:
		driver, ok := drivers.Lookup(name)
		if !ok {
			t.Fatalf("unknown test driver %s", name)
		}
		settings := make(map[string]string)
		for _, setting := range driver.Settings {
			settings[setting.Name] = matrixSecret
		}
		tracker, err := driver.New(native.Config{Base: base, Settings: settings, HTTP: srv.Client()})
		if err != nil {
			t.Fatalf("synthetic credentials rejected for %s", name)
		}
		if payload {
			_, err := tracker.Fetch(ctx, link)
			return err
		}
		return tracker.Test(ctx)
	}
}
