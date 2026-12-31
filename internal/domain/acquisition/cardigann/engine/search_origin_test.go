package engine

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/egress"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

type testSearchDoer func(*http.Request) (*http.Response, error)

func (f testSearchDoer) Do(req *http.Request) (*http.Response, error) { return f(req) }

func TestExtraSearchOriginRejectsRequests(t *testing.T) {
	const extra = "search.fixture.invalid"
	const site = "tracker.fixture.invalid"
	const secret = "fixture-secret-value"
	const settings = `
settings:
  - {name: endpoint, type: text, default: search.fixture.invalid}
  - {name: password, type: password}
`
	for _, tc := range []struct {
		name, path, search, blocks, redirect, code, host string
		user                                             map[string]string
	}{
		{name: "second origin", path: "https://" + extra + "/search\n    - path: https://second.invalid/search", code: "multiple-search-origins", host: "second.invalid"},
		{name: "conditional second origin", path: "https://" + extra + "/search\n    - path: '{{ if .Query.Year }}https://second.invalid/search{{ else }}browse{{ end }}'", code: "search-origin-dynamic", host: extra},
		{name: "http", path: "http://" + extra + "/search", code: "search-origin-https", host: extra},
		{name: "changed port", path: "https://" + extra + "/search", redirect: "https://" + extra + ":8443/private?key=" + secret, code: "off-site-url", host: extra},
		{name: "downgrade", path: "https://" + extra + "/search", redirect: "http://" + extra + "/private?key=" + secret, code: "off-site-url", host: extra},
		{name: "changed hostname", path: "https://{{ .Config.endpoint }}/search", user: map[string]string{"endpoint": "new.invalid"}, code: "search-origin-setting", host: "new.invalid"},
		{name: "redirect to site", path: "https://" + extra + "/search", redirect: "https://" + site + "/private?key=" + secret, code: "off-site-url", host: site},
		{name: "private", path: "https://192.168.1.2/search", code: "search-origin-public", host: "192.168.1.2"},
		{name: "loopback", path: "https://127.0.0.1/search", code: "search-origin-public", host: "127.0.0.1"},
		{name: "metadata", path: "https://169.254.169.254/search", code: "search-origin-public", host: "169.254.169.254"},
		{name: "IPv6 link local", path: "https://[fe80::1]/search", code: "search-origin-public", host: "fe80::1"},
		{name: "secret query", path: "https://" + extra + "/search?q={{ .Config.password }}", code: "search-origin-credentials", host: extra},
		{name: "secret form", path: "https://" + extra + "/search\n      method: post", search: "  inputs: {q: '{{ .Config.password }}'}\n", code: "search-origin-credentials", host: extra},
		{name: "secret header", path: "https://" + extra + "/search", search: "  headers: {X-Custom: ['{{ .Config.password }}']}\n", code: "search-origin-credentials", host: extra},
		{name: "authenticated definition", path: "https://" + extra + "/search", blocks: "login: {method: post, path: login.php}\n", code: "off-site-url", host: extra},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "id: fixture\nname: Fixture\ntype: public\nlinks: [https://" + site + "/]\ncaps: {}\n" +
				settings + tc.blocks + "search:\n  paths:\n    - path: " + tc.path + "\n" + tc.search +
				"  rows: {selector: tr}\n  fields: {title: {selector: td}}\n"
			def, err := Parse("fixture.yml", []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			base, _ := url.Parse(def.Links[0])
			user := tc.user
			if user == nil {
				user = map[string]string{}
			}
			user["password"] = secret
			client, err := NewClient(def, base, user, testSearchDoer(func(*http.Request) (*http.Response, error) {
				t.Fatal("search used the main client")
				return nil, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			var sent int
			client.SearchHTTP = testSearchDoer(func(req *http.Request) (*http.Response, error) {
				sent++
				if tc.redirect == "" || sent > 1 || req.URL.Host != extra {
					t.Fatal("refused request was sent")
				}
				return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {tc.redirect}}, Body: http.NoBody}, nil
			})
			_, err = client.Search(t.Context(), url.Values{"q": {"fixture"}})
			assertRefusedSearch(t, err, tc.code, tc.host, secret)
			if tc.name == "second origin" && !strings.Contains(def.UnsupportedReason(), "more than one extra search origin") {
				t.Fatalf("catalogue reason = %q", def.UnsupportedReason())
			}
		})
	}
}

func TestExtraSearchOriginOnlyForSearch(t *testing.T) {
	const host = "search.fixture.invalid"
	const target = "https://" + host + "/page?key=fixture-secret"
	search := strings.Replace(plainSearch, "- path: browse", "- path: https://"+host+"/search", 1)
	blocked := testSearchDoer(func(*http.Request) (*http.Response, error) {
		t.Fatal("refused request was sent")
		return nil, nil
	})
	for _, action := range []string{"login", "details", "download"} {
		t.Run(action, func(t *testing.T) {
			blocks := []string{plainCaps}
			if action == "login" {
				blocks = append(blocks, "login: {method: post, path: '"+target+"'}\n")
			}
			blocks = append(blocks, search)
			def := definition(t, blocks...)
			base, _ := url.Parse(def.Links[0])
			client, err := NewClient(def, base, nil, blocked)
			if err != nil {
				t.Fatal(err)
			}
			client.SearchHTTP = blocked
			link, _ := url.Parse(target)
			switch action {
			case "login":
				err = client.EnsureLogin(t.Context())
			case "details":
				_, err = client.pageFor(t.Context(), link, nil, nil, nil)
			case "download":
				_, err = client.Download(t.Context(), target)
			}
			assertRefusedSearch(t, err, "off-site-url", host, "fixture-secret")
		})
	}
}

func assertRefusedSearch(t *testing.T, err error, code, host, secret string) {
	t.Helper()
	var refused *DefinitionError
	if !errors.As(err, &refused) || refused.Code != code || refused.Host != host ||
		strings.Contains(err.Error(), "?") || strings.Contains(err.Error(), secret) {
		t.Fatalf("refusal = %v, want %s for %s", err, code, host)
	}
}

func TestPinnedSeparateSearchAddresses(t *testing.T) {
	dir := os.Getenv("BONNYREAD_CARDIGANN_VERIFIED_DIR")
	if dir == "" {
		t.Skip("run scripts/check-cardigann-golden for the pinned feed")
	}
	for _, tc := range []struct {
		name, host string
		tv         bool
	}{
		{"thepiratebay", "apibay.org", true},
		{"yts", "movies-api.accel.li", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join(dir, tc.name+".yml"))
			if err != nil {
				t.Fatal(err)
			}
			def, reason := Inspect(tc.name+".yml", data)
			if reason != "" || def.ExtraSearchOrigin() == nil || def.ExtraSearchOrigin().Hostname() != tc.host {
				t.Fatalf("extra origin or catalogue reason: %s", reason)
			}
			if _, hasTV := def.Caps().Modes["tv"]; hasTV != tc.tv {
				t.Fatalf("unexpected TV capability: %v", hasTV)
			}
			fixtureData, err := os.ReadFile(filepath.Join(filepath.Dir(publicCoverage), "recorded", tc.name+".yml.json"))
			if err != nil {
				t.Fatal(err)
			}
			movieBody := decodeRecorded(fixtureData).Cases[0].Body
			base, _ := url.Parse(def.Links[0])
			var received atomic.Int32
			upstream, roots := searchTLSFixture(t, tc.host, func(w http.ResponseWriter, req *http.Request) {
				for _, h := range []string{"Cookie", "Authorization", "Proxy-Authorization", "Referer", "X-Login", "X-FlareSolverr"} {
					if req.Header.Get(h) != "" {
						t.Errorf("extra search carried %s", h)
					}
				}
				if strings.Contains(req.URL.RequestURI(), "fixture-secret") {
					t.Error("extra search carried the secret setting")
				}
				received.Add(1)
				switch req.URL.Path {
				case "/fixture-results":
					body := movieBody
					if req.URL.Query().Has("tv") {
						body = json.RawMessage(`[{"id":"123","name":"Fixture.Show.S01E02.1080p","category":"208","info_hash":"1123456789abcdef0123456789abcdef01234567","added":"1760000000","size":"123456","seeders":"6","leechers":"1","imdb":"","username":"fixture","num_files":"1"}]`)
					}
					_, _ = w.Write(body)
				default:
					w.Header().Set("Set-Cookie", "search=isolated; Domain="+tc.host+"; Path=/")
					next := "/fixture-results"
					if strings.Contains(req.URL.Query().Get("q"), "s01e02") {
						next += "?tv=1"
					}
					w.Header().Set("Location", next)
					w.WriteHeader(http.StatusFound)
				}
			})
			proxy, connects := recordingSearchProxy(t, tc.host, upstream)
			policy := httpx.Policy{Purpose: "indexer", Host: base.Hostname(), RootCAs: roots,
				Proxy: &httpx.Proxy{Kind: "http", URL: proxy.URL}, DisableRetries: true}
			route, err := egress.NewTrackerSearchHTTP(policy, base, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(route.CloseIdleConnections)
			client, err := NewClient(def, base, nil, testSearchDoer(func(*http.Request) (*http.Response, error) {
				t.Fatal("search used the main HTTP or solver client")
				return nil, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			client.SearchHTTP = route
			var waits int
			client.Sleep = func(_ context.Context, delay time.Duration) error {
				if delay <= 0 {
					t.Fatal("expected a positive request delay")
				}
				waits++
				return nil
			}
			client.Now = func() time.Time { return suiteNow }
			client.SetCookies([]*http.Cookie{{Name: "login", Value: "fixture-secret"}}, suiteNow)
			// Even a cookie scoped to the API host in the main jar must stay isolated.
			client.jar.SetCookies(def.ExtraSearchOrigin(), []*http.Cookie{{Name: "legacy", Value: "fixture-secret"}})
			before := client.jar.Cookies(def.ExtraSearchOrigin())
			client.Config["password"] = "fixture-secret"
			modes := []struct {
				q        url.Values
				category int
			}{
				{url.Values{"t": {"movie"}, "q": {"Big Buck Bunny"}, "cat": {"2000"}}, 2000},
				{url.Values{"t": {"search"}}, 2000},
			}
			if tc.tv {
				modes = append(modes, struct {
					q        url.Values
					category int
				}{
					url.Values{"t": {"tvsearch"}, "q": {"Fixture Show"}, "season": {"1"}, "ep": {"2"}, "cat": {"5000"}}, 5000})
			}
			for _, mode := range modes {
				releases, err := client.Search(t.Context(), mode.q)
				if err != nil || len(releases) == 0 || !isMagnet(releases[0].Download) ||
					!releaseCategory(releases[0].Categories, mode.category) {
					t.Fatalf("search %s: %d releases, error %v", mode.q.Get("t"), len(releases), err)
				}
				payload, err := client.Download(t.Context(), releases[0].Download)
				if err != nil || payload.Magnet != releases[0].Download {
					t.Fatalf("returned magnet could not be grabbed: %v", err)
				}
			}
			if def.RequestDelay() > 0 && waits != 2*len(modes)-1 {
				t.Fatalf("rate slots skipped: %d waits for %d requests", waits, received.Load())
			}
			if int(received.Load()) != 2*len(modes) || connects.Load() == 0 ||
				!reflect.DeepEqual(before, client.jar.Cookies(def.ExtraSearchOrigin())) || len(client.Cookies()) != 1 {
				t.Fatalf("search traffic or cookie isolation failed: requests=%d, tunnels=%d", received.Load(), connects.Load())
			}
		})
	}
}

func releaseCategory(categories []int, group int) bool {
	for _, category := range categories {
		if category/1000*1000 == group {
			return true
		}
	}
	return false
}

func searchTLSFixture(t *testing.T, host string, serve http.HandlerFunc) (string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(serve)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return server.Listener.Addr().String(), roots
}

func recordingSearchProxy(t *testing.T, host, address string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var connects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodConnect || req.Host != host+":443" {
			t.Error("unexpected proxy destination")
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		connects.Add(1)
		upstream, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			t.Error(err)
			return
		}
		defer upstream.Close()
		client, buffers, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		_, _ = buffers.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = buffers.Flush()
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = io.Copy(upstream, buffers)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		<-done
	}))
	t.Cleanup(server.Close)
	return server, &connects
}
