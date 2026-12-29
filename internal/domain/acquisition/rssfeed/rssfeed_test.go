package rssfeed

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type serverDoer struct {
	server *httptest.Server
	seen   []*http.Request
}

// Do sends every request to the test server, whatever its host, so the
// client's own URL checks are what is tested.
func (d *serverDoer) Do(req *http.Request) (*http.Response, error) {
	d.seen = append(d.seen, req)
	target, _ := url.Parse(d.server.URL)
	clone := req.Clone(req.Context())
	clone.URL.Scheme, clone.URL.Host = target.Scheme, target.Host
	clone.RequestURI = ""
	return d.server.Client().Transport.RoundTrip(clone)
}

func newClient(t *testing.T, handler http.HandlerFunc, settings map[string]string) (*Client, *serverDoer) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	doer := &serverDoer{server: server}
	base, _ := url.Parse("https://tracker.example")
	if settings[SettingProtocol] == "usenet" {
		base, _ = url.Parse("https://nzb.example")
	}
	client, err := New(Config{Base: base, Settings: settings, HTTP: doer})
	if err != nil {
		t.Fatal(err)
	}
	return client, doer
}

func fixture(t *testing.T, name string) http.HandlerFunc {
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }
}

func TestTorrentFeedHeuristics(t *testing.T) {
	settings := map[string]string{SettingURL: "https://tracker.example/rss?passkey=SECRETPASSKEY1234", SettingCookie: "uid=1; pass=COOKIESECRET"}
	client, doer := newClient(t, fixture(t, "torrent.xml"), settings)
	page, err := client.Query(context.Background(), acquisition.RecentQuery([]int{2000}), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := doer.seen[0].Header.Get("Cookie"); got != "uid=1; pass=COOKIESECRET" {
		t.Fatalf("cookie = %q", got)
	}
	if page.Count != 5 || len(page.Releases) != 4 {
		t.Fatalf("count %d, releases %d", page.Count, len(page.Releases))
	}
	first := page.Releases[0]
	// The 39399 enclosure length is a placeholder; contentLength is larger
	// than the 8.5 GB in the description.
	if first.Size != 9126805504 || first.GUID != "abc-1" || first.Protocol != model.ProtocolTorrent {
		t.Fatalf("first = %+v", first)
	}
	if first.Download != "https://tracker.example/download/1/Movie.torrent?passkey=SECRETPASSKEY1234" {
		t.Fatalf("download = %q", first.Download)
	}
	if first.Attributes["infohash"] != "abcdef0123456789abcdef0123456789abcdef01" || first.Attributes["seeders"] != "12" ||
		first.Attributes["peers"] != "15" || first.Attributes["downloadvolumefactor"] != "0" {
		t.Fatalf("attributes = %v", first.Attributes)
	}
	if first.PublishedAt.IsZero() || len(first.Categories) != 0 {
		t.Fatalf("published %v, categories %v", first.PublishedAt, first.Categories)
	}
	second := page.Releases[1]
	if second.Download != "https://tracker.example/download.php/2/Other.torrent" || second.Size != 1610612736 || second.PublishedAt.IsZero() {
		t.Fatalf("second = %+v", second)
	}
	third := page.Releases[2]
	if !strings.HasPrefix(third.Download, "magnet:?xt=urn:btih:0123456789abcdef") || third.Size != 700_000_000 || third.GUID != "" {
		t.Fatalf("third = %+v", third)
	}
	if off := page.Releases[3]; off.Download != "" || off.Title != "Offsite.Movie.2021" {
		t.Fatalf("offsite = %+v", off)
	}
}

func TestUsenetFeed(t *testing.T) {
	settings := map[string]string{SettingURL: "https://nzb.example/rss?t=2000&r=RSSKEYSECRET99", SettingProtocol: "usenet"}
	client, _ := newClient(t, fixture(t, "usenet.xml"), settings)
	page, err := client.Query(context.Background(), acquisition.RecentQuery(nil), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Releases) != 1 {
		t.Fatalf("releases = %d", len(page.Releases))
	}
	r := page.Releases[0]
	if r.Protocol != model.ProtocolUsenet || r.Size != 4_000_000_000 || len(r.Categories) != 1 || r.Categories[0] != 2040 ||
		r.Attributes["imdb"] != "1234567" || r.GUID != "" || r.Title != "Usenet.Movie.2024.1080p.WEB-DL café" {
		t.Fatalf("release = %+v", r)
	}
	if !strings.HasPrefix(r.Download, "https://nzb.example/getnzb/77.nzb") {
		t.Fatalf("download = %q", r.Download)
	}
}

func TestAtomFeed(t *testing.T) {
	client, _ := newClient(t, fixture(t, "atom.xml"), map[string]string{SettingURL: "https://feeds.tracker.example/atom"})
	page, err := client.Query(context.Background(), acquisition.RecentQuery(nil), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	r := page.Releases[0]
	if r.Size != 2147483648 || r.Download != "https://tracker.example/dl/42.torrent" || r.GUID != "urn:uuid:42" || r.PublishedAt.IsZero() {
		t.Fatalf("release = %+v", r)
	}
}

func TestRecentOnly(t *testing.T) {
	client, doer := newClient(t, fixture(t, "torrent.xml"), map[string]string{SettingURL: "https://tracker.example/rss"})
	caps := client.Capabilities()
	if len(caps.Modes) != 1 || caps.Modes[Mode] == nil {
		t.Fatalf("modes = %v", caps.Modes)
	}
	for _, values := range []url.Values{{"t": {"search"}, "q": {"x"}}, {"t": {"movie"}, "imdbid": {"tt1"}}} {
		page, err := client.Query(context.Background(), values, 0, 100)
		if err != nil || page.Count != 0 {
			t.Fatalf("query %v = %+v, %v", values, page, err)
		}
	}
	if page, err := client.Query(context.Background(), acquisition.RecentQuery(nil), 100, 100); err != nil || page.Count != 0 {
		t.Fatalf("second page = %+v, %v", page, err)
	}
	if len(doer.seen) != 0 {
		t.Fatalf("requests = %d", len(doer.seen))
	}
}

func TestErrorsAndRedaction(t *testing.T) {
	for status, class := range map[int]string{401: "auth", 403: "auth", 302: "auth", 429: "rate_limited", 500: "transient"} {
		client, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "/login")
			w.WriteHeader(status)
		}, map[string]string{SettingURL: "https://tracker.example/rss"})
		err := client.Test(context.Background())
		var requestErr *acquisition.RequestError
		if !errors.As(err, &requestErr) || requestErr.Class != class {
			t.Fatalf("status %d: %v", status, err)
		}
	}
	client, _ := newClient(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("<html>login</html>")) },
		map[string]string{SettingURL: "https://tracker.example/rss"})
	var requestErr *acquisition.RequestError
	if err := client.Test(context.Background()); !errors.As(err, &requestErr) || requestErr.Class != "definition" {
		t.Fatalf("html: %v", err)
	}
	feed := `<rss><channel><item><title>Leak.SECRETPASSKEY1234.x</title><guid>g-SECRETPASSKEY1234</guid></item></channel></rss>`
	client, _ = newClient(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(feed)) },
		map[string]string{SettingURL: "https://tracker.example/rss?passkey=SECRETPASSKEY1234"})
	page, err := client.Query(context.Background(), acquisition.RecentQuery(nil), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if r := page.Releases[0]; strings.Contains(r.Title, "SECRET") || r.GUID != "" {
		t.Fatalf("release = %+v", r)
	}
}

func TestFetch(t *testing.T) {
	client, doer := newClient(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("d4:infoe")) },
		map[string]string{SettingURL: "https://tracker.example/rss", SettingCookie: "a=b"})
	data, err := client.Fetch(context.Background(), "https://tracker.example/dl/1.torrent", true)
	if err != nil || string(data) != "d4:infoe" || doer.seen[0].Header.Get("Cookie") != "a=b" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
	for _, raw := range []string{"https://evil.example/1.torrent", "http://tracker.example/1.torrent", "https://user@tracker.example/1"} {
		if _, err := client.Fetch(context.Background(), raw, true); err == nil {
			t.Fatalf("fetched %s", raw)
		}
	}
	if _, err := client.Fetch(context.Background(), "https://tracker.example/1.nzb", false); err == nil {
		t.Fatal("torrent feed fetched an NZB")
	}
	if len(doer.seen) != 1 {
		t.Fatalf("requests = %d", len(doer.seen))
	}
}

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		settings map[string]string
		ok       bool
	}{
		{map[string]string{SettingURL: "https://tracker.example/rss"}, true},
		{map[string]string{SettingURL: "https://rss.tracker.example/key", SettingProtocol: "usenet"}, true},
		{map[string]string{}, false},
		{map[string]string{SettingURL: "https://other.example/rss"}, false},
		{map[string]string{SettingURL: "https://eviltracker.example/rss"}, false},
		{map[string]string{SettingURL: "http://tracker.example/rss"}, false},
		{map[string]string{SettingURL: "https://tracker.example/rss", SettingProtocol: "ddl"}, false},
		{map[string]string{SettingURL: "https://tracker.example/rss", "apikey": "x"}, false},
		{map[string]string{SettingURL: "https://tracker.example/rss", SettingCookie: "a=b\r\nX: y"}, false},
	} {
		if err := Validate("https://tracker.example", tc.settings); (err == nil) != tc.ok {
			t.Errorf("Validate(%v) = %v", tc.settings, err)
		}
	}
}

func TestParseSize(t *testing.T) {
	for text, want := range map[string]int64{"123": 123, "1.5 GiB": 1610612736, "700 MB": 700_000_000, "2 kb": 2000, "1 TB": 1e12, "junk": 0} {
		if got := parseSize(text); got != want {
			t.Errorf("parseSize(%q) = %d, want %d", text, got, want)
		}
	}
}
