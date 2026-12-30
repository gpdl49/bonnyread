package app

// A native PassThePopcorn indexer against a synthetic API: the responses are
// project-authored fixtures, never recorded from a real account.

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestNativeIndexerSearchRSSAndGrab(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	const apiKey = "ptp synthetic api key"
	var searches, grabs atomic.Int32
	torrent := []byte("d4:infod4:name7:lanterne")
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("ApiUser") != "ana" || r.Header.Get("ApiKey") != apiKey {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Query().Get("action") {
		case "download":
			grabs.Add(1)
			w.Write(torrent)
		default:
			searches.Add(1)
			fmt.Fprintf(w, `{"TotalResults":"1","Page":"1","AuthKey":"AK","PassKey":"PK","Movies":[{"GroupId":"9","Title":"Lantern Harbor","Year":"2024","ImdbId":"1234567",
"Torrents":[{"Id":"77","Resolution":"1080p","Size":"1500000000","UploadTime":"%s","Snatched":"1","Seeders":"12","Leechers":"0",
"ReleaseName":"Lantern.Harbor.2024.1080p.WEB-DL.H264-Grp","Checked":true,"GoldenPopcorn":false,"Scene":false,"FreeleechType":"Freeleech"}]}]}`, time.Now().UTC().Add(-time.Hour).Format(time.DateTime))
		}
	}))
	defer site.Close()

	drivers, err := app.ListNativeIndexerDrivers(ctx)
	if err != nil || len(drivers) < 2 {
		t.Fatalf("drivers = %+v, %v", drivers, err)
	}
	create := func(name, definitionID string, settings map[string]string) (gen.Indexer, error) {
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: name, Driver: "native", BaseUrl: site.URL + "/",
			DefinitionId: &definitionID, Settings: &settings})
		return row, err
	}
	var problem *httpapi.Problem
	if _, err := create("PTP", "nope", map[string]string{}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("unknown driver = %v", err)
	}
	if _, err := create("PTP", "passthepopcorn", map[string]string{"apiuser": "ana"}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("missing key = %v", err)
	}
	if _, err := create("PTP", "passthepopcorn", map[string]string{"apiuser": "ana", "apikey": apiKey, "cookie": "x"}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("unknown setting = %v", err)
	}
	created, err := create("PTP", "passthepopcorn", map[string]string{"apiuser": "ana", "apikey": apiKey})
	if err != nil {
		t.Fatal(err)
	}
	if created.Protocol != "torrent" || created.Driver != "native" || created.DefinitionId == nil || *created.DefinitionId != "passthepopcorn" ||
		created.SettingsSet == nil || strings.Join(*created.SettingsSet, ",") != "apikey,apiuser" {
		t.Fatalf("created = %+v", created)
	}
	tested, _, err := app.TestIndexer(ctx, created.Id.String())
	if err != nil || tested.Capabilities == nil || len(tested.Capabilities.Modes["movie"]) == 0 {
		t.Fatalf("test connection = %+v, %v", tested.Capabilities, err)
	}

	row, err := managed.ReadIndexer(ctx, app.store.Catalog, created.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	if config := managed.IndexerRateConfig(row); config.Interval < 2e9 {
		t.Fatalf("native spacing = %v", config.Interval)
	}
	caps, err := app.managed.IndexerCaps(ctx, row, "interactive", false)
	if err != nil {
		t.Fatal(err)
	}
	client, err := app.managed.OutboundIndexer(ctx, row, "interactive")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	categories := acquisition.ExpandCategories(row.MovieCategories, caps)
	queries := acquisition.MovieQueries(acquisition.Movie{Title: "Lantern Harbor", Year: 2024, ExternalIDs: []string{"imdb:tt1234567"}}, caps, row.SearchParameters, categories)
	if len(queries) == 0 {
		t.Fatalf("no movie queries for caps %+v", caps)
	}
	releases, _, err := app.managed.IndexerPages(ctx, row, client, "interactive", caps, queries[0], categories, nil)
	if err != nil || len(releases) != 1 || releases[0].Protocol != model.ProtocolTorrent ||
		releases[0].Attributes["downloadvolumefactor"] != "0" || releases[0].Download == "" {
		t.Fatalf("search releases = %+v, %v", releases, err)
	}
	for _, value := range []string{releases[0].Title, releases[0].GUID} {
		if strings.Contains(value, apiKey) || strings.Contains(value, "PK") {
			t.Fatalf("credential in %q", value)
		}
	}

	rss, _, err := app.managed.PollIndexerRSS(ctx, row)
	if err != nil || len(rss) != 1 || rss[0].Key != releases[0].Key {
		t.Fatalf("rss = %+v, %v", rss, err)
	}
	data, err := app.managed.FetchIndexerPayload(ctx, row, releases[0].Download, true)
	if err != nil || !bytes.Equal(data, torrent) || grabs.Load() != 1 {
		t.Fatalf("grab = %q, %v", data, err)
	}
	if _, err := app.managed.FetchIndexerPayload(ctx, row, "https://elsewhere.invalid/x.torrent", true); err == nil {
		t.Fatal("grab from a foreign host succeeded")
	}

	// Wrong credentials surface as an auth failure from Test.
	bad, err := create("PTP wrong", "passthepopcorn", map[string]string{"apiuser": "ana", "apikey": "wrong"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.TestIndexer(ctx, bad.Id.String()); !errors.As(err, &problem) || problem.Code != "upstream_auth_failed" {
		t.Fatalf("wrong key = %v", err)
	}
}

// TestNativeIndexerSessionToken checks that an Avistaz-family token is stored
// in the shared IndexerSession row and reused by later clients.
func TestNativeIndexerSessionToken(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testNativeIndexerSessionToken(t, openIndexerTestApp(t)) })
	t.Run("postgres", func(t *testing.T) {
		config := indexerTestConfig(t)
		config.Database = store.PostgreSQL(storetest.PostgresDSN(t))
		testNativeIndexerSessionToken(t, openTestApp(t, config))
	})
}

func testNativeIndexerSessionToken(t *testing.T, app *App) {
	ctx := t.Context()
	var logins atomic.Int32
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/jackett/auth":
			logins.Add(1)
			fmt.Fprint(w, `{"token":"TOKEN","expiry":3600}`)
		case "/api/v1/jackett/torrents":
			if r.Header.Get("Authorization") != "Bearer TOKEN" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"data":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()
	definitionID := "privatehd"
	settings := map[string]string{"username": "ana", "password": "pw", "pid": "pid"}
	created, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "PHD", Driver: "native", BaseUrl: site.URL + "/",
		DefinitionId: &definitionID, Settings: &settings})
	if err != nil {
		t.Fatal(err)
	}
	row, err := managed.ReadIndexer(ctx, app.store.Catalog, created.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		client, err := app.managed.OutboundIndexer(ctx, row, "interactive")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Query(ctx, acquisition.RecentQuery(nil), 0, 100); err != nil {
			t.Fatal(err)
		}
		client.CloseIdleConnections()
	}
	if logins.Load() != 1 {
		t.Fatalf("logins = %d", logins.Load())
	}
	session, err := app.store.Catalog.IndexerSession.Query().Only(ctx)
	if err != nil || len(session.Cookies) != 1 || session.Cookies[0].Value != "TOKEN" || session.Cookies[0].Expires == 0 {
		t.Fatalf("session = %+v, %v", session, err)
	}
}
