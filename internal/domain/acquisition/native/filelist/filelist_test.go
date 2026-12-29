package filelist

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
		if r.URL.Path == "/download.php" {
			_, _ = io.WriteString(w, "d4:infod4:name1:xee")
			return
		}
		if r.URL.Path != "/api.php" {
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

func TestQueryMapsTorrents(t *testing.T) {
	var seen []url.Values
	_, tracker := server(t, fixture(t, "search.json", &seen))
	page, err := tracker.Query(context.Background(), url.Values{"t": {"tvsearch"}, "q": {"Example"}, "imdbid": {"1234567"}, "season": {"1"}, "ep": {"2"}}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	q := seen[0]
	for name, value := range map[string]string{"username": "USER", "passkey": "PASSKEY", "action": "search-torrents",
		"type": "imdb", "query": "tt1234567", "season": "1", "episode": "2"} {
		if q.Get(name) != value {
			t.Errorf("query %s = %q, want %q", name, q.Get(name), value)
		}
	}
	if page.Count != 3 || len(page.Releases) != 2 {
		t.Fatalf("page = %#v", page)
	}
	r := page.Releases[0]
	if r.Title != "Example.Film.2019.1080p.BluRay.x264-GRP" || r.GUID != "https://filelist.io/details.php?id=3001" ||
		r.Size != 12000000000 || !r.PublishedAt.Equal(time.Date(2025, 6, 1, 12, 30, 0, 0, time.UTC)) {
		t.Fatalf("release = %#v", r)
	}
	if len(r.Categories) != 2 || r.Categories[0] != 2000 || r.Categories[1] != 2040 || page.Releases[1].Categories[1] != 5045 {
		t.Errorf("categories = %v %v", r.Categories, page.Releases[1].Categories)
	}
	want := map[string]string{"seeders": "50", "peers": "53", "grabs": "200", "imdbid": "1234567",
		"downloadvolumefactor": "0", "uploadvolumefactor": "2", "tags": "internal,approved"}
	for name, value := range want {
		if r.Attributes[name] != value {
			t.Errorf("attribute %s = %q, want %q", name, r.Attributes[name], value)
		}
	}
	second := page.Releases[1].Attributes
	if second["downloadvolumefactor"] != "1" || second["uploadvolumefactor"] != "1" || second["tags"] != "" || second["imdbid"] != "" {
		t.Errorf("second release attributes = %v", second)
	}
	data, err := tracker.Fetch(context.Background(), r.Download)
	if err != nil || string(data) != "d4:infod4:name1:xee" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
}

func TestRecentEmptyAndUnsupported(t *testing.T) {
	var seen []url.Values
	_, tracker := server(t, fixture(t, "empty.json", &seen))
	page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 0, 100)
	if err != nil || page.Count != 0 || len(page.Releases) != 0 {
		t.Fatalf("page = %#v, %v", page, err)
	}
	if len(seen) != 1 || seen[0].Get("action") != "latest-torrents" || seen[0].Get("limit") != "100" {
		t.Fatalf("recent query = %v", seen)
	}
	if page, err := tracker.Query(context.Background(), url.Values{"t": {"tvsearch"}, "tvdbid": {"9"}}, 0, 100); err != nil || page.Count != 0 {
		t.Errorf("tvdb only = %#v, %v", page, err)
	}
	if page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 100, 100); err != nil || page.Count != 0 {
		t.Errorf("second page = %#v, %v", page, err)
	}
	if len(seen) != 1 {
		t.Fatalf("requests = %d", len(seen))
	}
}

func TestParams(t *testing.T) {
	got, ok := Params(native.ParseCriteria(url.Values{"t": {"movie"}, "q": {"Example Film"}}))
	if !ok || got.Get("type") != "name" || got.Get("query") != "Example Film" || got.Has("season") {
		t.Errorf("name query = %v %v", got, ok)
	}
	got, ok = Params(native.ParseCriteria(url.Values{"t": {"tvsearch"}, "q": {"Example"}, "season": {"2024"}, "ep": {"03/07"}}))
	if !ok || got.Get("query") != "Example 2024.03.07" || got.Has("season") || got.Has("episode") {
		t.Errorf("daily query = %v %v", got, ok)
	}
}

func TestErrorsAreClassified(t *testing.T) {
	for name, c := range map[string]struct {
		handler func(http.ResponseWriter, *http.Request)
		class   string
	}{
		"status": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, "auth"},
		"login":  {func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>Login</html>") }, "auth"},
		"error":  {fixture(t, "invalid_passkey.json", nil), "auth"},
		"429":    {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, "rate_limited"},
		"limit":  {fixture(t, "call_limit.json", nil), "rate_limited"},
	} {
		_, tracker := server(t, c.handler)
		var requestErr *acquisition.RequestError
		if err := tracker.Test(context.Background()); !errors.As(err, &requestErr) || requestErr.Class != c.class {
			t.Errorf("%s: err = %v, want %s", name, err, c.class)
		}
		if name == "limit" && requestErr != nil && requestErr.RetryAt.IsZero() {
			t.Error("rate limit without retry time")
		}
	}
}

func TestFetchRejectsOtherHostsAndLoginPages(t *testing.T) {
	srv, tracker := server(t, fixture(t, "empty.json", nil))
	var requestErr *acquisition.RequestError
	if _, err := tracker.Fetch(context.Background(), "https://evil.example/download.php"); !errors.As(err, &requestErr) || requestErr.Class != "definition" {
		t.Errorf("foreign host err = %v", err)
	}
	if _, err := tracker.Fetch(context.Background(), srv.URL+"/login.php"); !errors.As(err, &requestErr) || requestErr.Class != "auth" {
		t.Errorf("login page err = %v", err)
	}
}
