package ptp

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	tracker, err := Driver.New(native.Config{Base: base, Settings: map[string]string{"apiuser": "USER", "apikey": "KEY"}, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return srv, tracker
}

func fixture(t *testing.T) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("ApiUser") != "USER" || r.Header.Get("ApiKey") != "KEY" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("action") == "download" {
			_, _ = io.WriteString(w, "d4:infod4:name1:xee")
			return
		}
		data, err := os.ReadFile("testdata/search.json")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
	}
}

func TestQueryMapsMovies(t *testing.T) {
	var seen url.Values
	handler := fixture(t)
	_, tracker := server(t, func(w http.ResponseWriter, r *http.Request) {
		seen = r.URL.Query()
		handler(w, r)
	})
	page, err := tracker.Query(context.Background(), url.Values{"t": {"movie"}, "imdbid": {"1234567"}}, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if seen.Get("searchstr") != "tt1234567" || seen.Get("json") != "noredirect" {
		t.Fatalf("query = %v", seen)
	}
	if page.Count != 2 || len(page.Releases) != 2 {
		t.Fatalf("page = %#v", page)
	}
	r := page.Releases[0]
	if r.Title != "Example.Film.2019.1080p.BluRay.x264-GRP" || r.Size != 12000000000 ||
		!r.PublishedAt.Equal(time.Date(2025, 6, 1, 12, 30, 0, 0, time.UTC)) {
		t.Fatalf("release = %#v", r)
	}
	if len(r.Categories) != 2 || r.Categories[1] != 2040 || page.Releases[1].Categories[1] != 2045 {
		t.Fatalf("categories = %v %v", r.Categories, page.Releases[1].Categories)
	}
	want := map[string]string{"seeders": "50", "peers": "53", "grabs": "200", "imdbid": "1234567",
		"downloadvolumefactor": "0.5", "uploadvolumefactor": "1", "tags": "golden,approved"}
	for name, value := range want {
		if r.Attributes[name] != value {
			t.Errorf("attribute %s = %q, want %q", name, r.Attributes[name], value)
		}
	}
	if page.Releases[1].Attributes["tags"] != "scene" || page.Releases[1].Attributes["downloadvolumefactor"] != "1" {
		t.Errorf("second release attributes = %v", page.Releases[1].Attributes)
	}
	data, err := tracker.Fetch(context.Background(), r.Download)
	if err != nil || string(data) != "d4:infod4:name1:xee" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
}

func TestQueryOnlyReadsFirstPageAndSkipsTV(t *testing.T) {
	requests := 0
	handler := fixture(t)
	_, tracker := server(t, func(w http.ResponseWriter, r *http.Request) { requests++; handler(w, r) })
	if page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 100, 100); err != nil || page.Count != 0 {
		t.Fatalf("second page = %#v, %v", page, err)
	}
	if page, err := tracker.Query(context.Background(), url.Values{"t": {"tvsearch"}, "q": {"x"}}, 0, 100); err != nil || page.Count != 0 {
		t.Fatalf("tv = %#v, %v", page, err)
	}
	if page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 0, 1); err != nil || len(page.Releases) != 1 || page.Count != 2 {
		t.Fatalf("limited = %#v, %v", page, err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d", requests)
	}
}

func TestAuthFailures(t *testing.T) {
	for name, handler := range map[string]func(http.ResponseWriter, *http.Request){
		"status": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) },
		"login":  func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>Login</html>") },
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

func TestFetchRejectsOtherHosts(t *testing.T) {
	_, tracker := server(t, fixture(t))
	var requestErr *acquisition.RequestError
	if _, err := tracker.Fetch(context.Background(), "https://evil.example/torrents.php"); !errors.As(err, &requestErr) || requestErr.Class != "definition" {
		t.Fatalf("err = %v", err)
	}
}
