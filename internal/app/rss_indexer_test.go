package app

// A generic RSS indexer (ACQ-021) against a synthetic cookie-authenticated
// feed: the feed is a project-authored fixture, not a recording.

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
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestRSSIndexerPollAndGrab(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	const passkey, cookie = "rsspasskey0123456789", "uid=7; pass=cookiesecret42"
	var feeds, grabs atomic.Int32
	torrent := []byte("d4:infod4:name7:lanterne")
	var site *httptest.Server
	site = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != cookie {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/rss":
			if r.URL.Query().Get("passkey") != passkey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			feeds.Add(1)
			fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel>
<item><title>Lantern.Harbor.2024.1080p.WEB-DL.H264-Grp</title><guid>t-77</guid>
<pubDate>%s</pubDate><description>Size: 1.5 GB</description>
<enclosure url="%s/download/77.torrent?passkey=%s" length="39399" type="application/x-bittorrent"/></item>
</channel></rss>`, time.Now().UTC().Add(-time.Hour).Format(time.RFC1123Z), site.URL, passkey)
		case "/download/77.torrent":
			grabs.Add(1)
			w.Write(torrent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer site.Close()

	create := func(name string, settings map[string]string) (gen.Indexer, error) {
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: name, Driver: "rss", BaseUrl: site.URL + "/", Settings: &settings})
		return row, err
	}
	var problem *httpapi.Problem
	for _, settings := range []map[string]string{
		{},
		{"url": "https://elsewhere.invalid/rss"},
		{"url": site.URL + "/rss", "protocol": "ddl"},
		{"url": site.URL + "/rss", "apikey": "x"},
	} {
		if _, err := create("Bad", settings); !errors.As(err, &problem) || problem.Status != 400 {
			t.Fatalf("settings %v = %v", settings, err)
		}
	}
	created, err := create("Feed", map[string]string{"url": site.URL + "/rss?passkey=" + passkey, "cookie": cookie})
	if err != nil {
		t.Fatal(err)
	}
	if created.Protocol != "torrent" || created.Driver != "rss" || created.SettingsSet == nil ||
		strings.Join(*created.SettingsSet, ",") != "cookie,url" || created.DefinitionId != nil {
		t.Fatalf("created = %+v", created)
	}
	tested, _, err := app.TestIndexer(ctx, created.Id.String())
	if err != nil || tested.Capabilities == nil || len(tested.Capabilities.Modes) != 1 {
		t.Fatalf("test connection = %+v, %v", tested.Capabilities, err)
	}

	row, err := managed.ReadIndexer(ctx, app.store.Catalog, created.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	caps, err := app.managed.IndexerCaps(ctx, row, "interactive", false)
	if err != nil {
		t.Fatal(err)
	}
	// Search never queries a feed: it offers no search mode.
	categories := acquisition.ExpandCategories(row.MovieCategories, caps)
	if queries := acquisition.MovieQueries(acquisition.Movie{Title: "Lantern Harbor", Year: 2024}, caps, row.SearchParameters, categories); len(queries) != 0 {
		t.Fatalf("movie queries = %v", queries)
	}
	before := feeds.Load()
	rss, _, err := app.managed.PollIndexerRSS(ctx, row)
	if err != nil || len(rss) != 1 || rss[0].Protocol != model.ProtocolTorrent || rss[0].Size != 1_500_000_000 || feeds.Load() != before+1 {
		t.Fatalf("rss = %+v, %v", rss, err)
	}
	if strings.Contains(rss[0].Title, passkey) || rss[0].GUID != "t-77" {
		t.Fatalf("release = %+v", rss[0])
	}
	data, err := app.managed.FetchIndexerPayload(ctx, row, rss[0].Download, true)
	if err != nil || !bytes.Equal(data, torrent) || grabs.Load() != 1 {
		t.Fatalf("grab = %q, %v", data, err)
	}
	if _, err := app.managed.FetchIndexerPayload(ctx, row, "https://elsewhere.invalid/x.torrent", true); err == nil {
		t.Fatal("grab from a foreign host succeeded")
	}
	if _, err := app.managed.FetchIndexerPayload(ctx, row, rss[0].Download, false); err == nil {
		t.Fatal("NZB grab from a torrent feed succeeded")
	}

	usenet, err := create("Usenet feed", map[string]string{"url": site.URL + "/rss", "protocol": "usenet"})
	if err != nil || usenet.Protocol != "usenet" {
		t.Fatalf("usenet = %+v, %v", usenet, err)
	}
	// A wrong cookie surfaces as an auth failure from Test.
	bad, err := create("Wrong cookie", map[string]string{"url": site.URL + "/rss?passkey=" + passkey, "cookie": "uid=7; pass=nope"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.TestIndexer(ctx, bad.Id.String()); !errors.As(err, &problem) || problem.Code != "upstream_auth_failed" {
		t.Fatalf("wrong cookie = %v", err)
	}
}
