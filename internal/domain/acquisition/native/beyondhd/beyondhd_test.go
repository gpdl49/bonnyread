package beyondhd

import (
	"context"
	"encoding/json"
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

func server(t *testing.T, handler func(*httptest.Server) http.HandlerFunc) (*httptest.Server, native.Tracker) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(srv)(w, r) }))
	t.Cleanup(srv.Close)
	base, _ := url.Parse(srv.URL + "/")
	tracker, err := Driver.New(native.Config{Base: base, Settings: map[string]string{"apikey": "APIKEY", "rsskey": "RSSKEY"}, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return srv, tracker
}

func fixture(t *testing.T, body *map[string]any) func(*httptest.Server) http.HandlerFunc {
	return func(srv *httptest.Server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/torrent/download/") {
				if !strings.HasSuffix(r.URL.Path, ".RSSKEY") {
					io.WriteString(w, "<html>login</html>")
					return
				}
				io.WriteString(w, "d4:infodee")
				return
			}
			if r.Method != http.MethodPost || r.URL.Path != "/api/torrents/APIKEY" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if body != nil {
				json.NewDecoder(r.Body).Decode(body)
			}
			data, err := os.ReadFile("testdata/search.json")
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(strings.ReplaceAll(string(data), "{{server}}", srv.URL)))
		}
	}
}

func TestQueryMapsResults(t *testing.T) {
	var body map[string]any
	srv, tracker := server(t, fixture(t, &body))
	page, err := tracker.Query(context.Background(), url.Values{"t": {"movie"}, "imdbid": {"1234567"}}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if body["action"] != "search" || body["rsskey"] != "RSSKEY" || body["imdb_id"] != "tt1234567" || body["categories"] != "Movies" || body["page"] != float64(1) {
		t.Fatalf("body = %v", body)
	}
	if page.Count != 3 || len(page.Releases) != 2 {
		t.Fatalf("page = %#v", page)
	}
	r := page.Releases[0]
	if r.GUID != srv.URL+"/torrents/4001" || r.Size != 60000000000 || !r.PublishedAt.Equal(time.Date(2025, 6, 1, 12, 30, 0, 0, time.UTC)) ||
		len(r.Categories) != 2 || r.Categories[1] != 2045 {
		t.Fatalf("release = %#v", r)
	}
	want := map[string]string{"seeders": "25", "peers": "26", "grabs": "80", "imdbid": "1234567", "tmdbid": "555",
		"infohash": "aaaabbbbccccddddeeeeffff0000111122223333", "downloadvolumefactor": "0.5", "uploadvolumefactor": "1", "tags": "internal"}
	for name, value := range want {
		if r.Attributes[name] != value {
			t.Errorf("attribute %s = %q, want %q", name, r.Attributes[name], value)
		}
	}
	tv := page.Releases[1]
	if tv.Categories[1] != 5040 || tv.Attributes["downloadvolumefactor"] != "0" || tv.Attributes["tmdbid"] != "77" {
		t.Errorf("tv release = %#v", tv)
	}
	if data, err := tracker.Fetch(context.Background(), r.Download); err != nil || string(data) != "d4:infodee" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
	var requestErr *acquisition.RequestError
	if _, err := tracker.Fetch(context.Background(), "https://evil.example/torrent/download/x.RSSKEY"); !errors.As(err, &requestErr) || requestErr.Class != "definition" {
		t.Errorf("foreign host = %v", err)
	}
	if _, err := tracker.Fetch(context.Background(), srv.URL+"/torrent/download/x.WRONG"); !errors.As(err, &requestErr) || requestErr.Class != "auth" {
		t.Errorf("login page = %v", err)
	}
	if page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 100, 100); err != nil || page.Count != 0 {
		t.Errorf("second page = %#v, %v", page, err)
	}
}

func TestBody(t *testing.T) {
	body, ok := Body(native.ParseCriteria(url.Values{"t": {"tvsearch"}, "q": {"Example Show"}, "season": {"1"}, "ep": {"2"}}))
	if !ok || body["search"] != "Example Show S01E02" || body["categories"] != "TV" {
		t.Fatalf("tv body = %v", body)
	}
	if body, _ := Body(native.ParseCriteria(url.Values{"t": {"tvsearch"}, "q": {"Show"}, "season": {"3"}})); body["search"] != "Show S03" {
		t.Fatalf("season body = %v", body)
	}
	if _, ok := Body(native.ParseCriteria(url.Values{"t": {"tvsearch"}, "tvdbid": {"9"}})); ok {
		t.Fatal("tvdb-only query accepted")
	}
	if body, ok := Body(native.ParseCriteria(url.Values{"t": {"search"}})); !ok || len(body) != 1 {
		t.Fatalf("recent body = %v", body)
	}
}

func TestErrorsAreClassified(t *testing.T) {
	for payload, class := range map[string]string{`{"status_code":0,"status_message":"Invalid API key"}`: "auth",
		`{"status_code":0,"status_message":"Rate limit exceeded"}`: "rate_limited", `{"status_code":0}`: "transient", `<html>`: "definition"} {
		_, tracker := server(t, func(*httptest.Server) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, payload) }
		})
		var requestErr *acquisition.RequestError
		if err := tracker.Test(context.Background()); !errors.As(err, &requestErr) || requestErr.Class != class {
			t.Errorf("%s: err = %v, want %s", payload, err, class)
		}
	}
}
