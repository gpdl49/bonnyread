package animebytes

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
)

// Fixture-only: see testdata/README.md.

func server(t *testing.T, handler func(http.ResponseWriter, *http.Request)) (*httptest.Server, native.Tracker) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	base, _ := url.Parse(srv.URL + "/")
	tracker, err := Driver.New(native.Config{Base: base, Settings: map[string]string{"username": "USER", "passkey": "PASSKEY"}, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return srv, tracker
}

func fixture(t *testing.T, name string, seen *[]url.Values) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/download/PASSKEY") {
			_, _ = io.WriteString(w, "d4:infod4:name1:xee")
			return
		}
		if r.URL.Path != "/scrape.php" {
			_, _ = io.WriteString(w, "<html>Login</html>")
			return
		}
		if seen != nil {
			*seen = append(*seen, r.URL.Query())
		}
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Error(err)
		}
		_, _ = io.WriteString(w, strings.ReplaceAll(string(data), "{{server}}", "http://"+r.Host))
	}
}

func TestQueryMapsGroups(t *testing.T) {
	var seen []url.Values
	_, tracker := server(t, fixture(t, "search.json", &seen))
	page, err := tracker.Query(context.Background(), url.Values{"t": {"tvsearch"}, "q": {"Example"}, "season": {"1"}, "ep": {"2"}}, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	q := seen[0]
	for name, value := range map[string]string{"torrent_pass": "PASSKEY", "username": "USER", "type": "anime", "searchstr": "Example", "limit": "100"} {
		if q.Get(name) != value {
			t.Errorf("query %s = %q, want %q", name, q.Get(name), value)
		}
	}
	if q.Has("season") || q.Has("ep") {
		t.Errorf("season sent: %v", q)
	}
	if page.Count != 2 || page.Total != nil || len(page.Releases) != 2 {
		t.Fatalf("page = %#v", page)
	}
	r := page.Releases[0]
	if r.Title != "Example Series 2020 [Blu-ray | MKV | h264 | 1080p | FLAC 2.0 | Softsubs (Group)]" ||
		r.GUID != "https://animebytes.tv/torrent/2001/group" || r.Size != 9000000000 ||
		!r.PublishedAt.Equal(time.Date(2025, 6, 1, 12, 30, 0, 0, time.UTC)) {
		t.Fatalf("release = %#v", r)
	}
	if len(r.Categories) != 2 || r.Categories[0] != 5000 || r.Categories[1] != 5070 {
		t.Errorf("tv categories = %v", r.Categories)
	}
	if m := page.Releases[1].Categories; len(m) != 2 || m[0] != 2000 || m[1] != 2045 {
		t.Errorf("movie categories = %v", m)
	}
	want := map[string]string{"seeders": "10", "peers": "12", "grabs": "40", "downloadvolumefactor": "0", "uploadvolumefactor": "2"}
	for name, value := range want {
		if r.Attributes[name] != value {
			t.Errorf("attribute %s = %q, want %q", name, r.Attributes[name], value)
		}
	}
	if strings.Contains(r.GUID+r.Title, "PASSKEY") {
		t.Error("passkey leaked")
	}
	data, err := tracker.Fetch(context.Background(), r.Download)
	if err != nil || string(data) != "d4:infod4:name1:xee" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
}

func TestRecentEmptyAndUnsupported(t *testing.T) {
	var seen []url.Values
	_, tracker := server(t, fixture(t, "empty.json", &seen))
	page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 0, 50)
	if err != nil || page.Count != 0 || len(page.Releases) != 0 {
		t.Fatalf("page = %#v, %v", page, err)
	}
	if len(seen) != 1 || seen[0].Get("searchstr") != "" || seen[0].Get("limit") != "50" {
		t.Fatalf("recent query = %v", seen)
	}
	for _, values := range []url.Values{
		{"t": {"movie"}, "imdbid": {"1234567"}},
		{"t": {"tvsearch"}, "tvdbid": {"9"}},
		{"t": {"tvsearch"}, "season": {"1"}},
	} {
		if page, err := tracker.Query(context.Background(), values, 0, 50); err != nil || page.Count != 0 {
			t.Errorf("%v = %#v, %v", values, page, err)
		}
	}
	if page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 50, 50); err != nil || page.Count != 0 {
		t.Errorf("second page = %#v, %v", page, err)
	}
	if len(seen) != 1 {
		t.Fatalf("requests = %d", len(seen))
	}
}

func TestAuthFailures(t *testing.T) {
	for name, handler := range map[string]func(http.ResponseWriter, *http.Request){
		"status": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"login":  func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>Login</html>") },
		"error":  fixture(t, "invalid_passkey.json", nil),
	} {
		_, tracker := server(t, handler)
		var requestErr *acquisition.RequestError
		if err := tracker.Test(context.Background()); !errors.As(err, &requestErr) || requestErr.Class != "auth" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestRateLimit(t *testing.T) {
	_, tracker := server(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	var requestErr *acquisition.RequestError
	if err := tracker.Test(context.Background()); !errors.As(err, &requestErr) || requestErr.Class != "rate_limited" || requestErr.RetryAt.IsZero() {
		t.Fatalf("err = %v", err)
	}
}

func TestFetchRejectsOtherHostsAndLoginPages(t *testing.T) {
	srv, tracker := server(t, fixture(t, "empty.json", nil))
	var requestErr *acquisition.RequestError
	if _, err := tracker.Fetch(context.Background(), "https://evil.example/x.torrent"); !errors.As(err, &requestErr) || requestErr.Class != "definition" {
		t.Errorf("foreign host err = %v", err)
	}
	if _, err := tracker.Fetch(context.Background(), srv.URL+"/login"); !errors.As(err, &requestErr) || requestErr.Class != "auth" {
		t.Errorf("login page err = %v", err)
	}
}
