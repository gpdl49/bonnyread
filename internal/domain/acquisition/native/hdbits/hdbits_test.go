package hdbits

import (
	"context"
	"encoding/json"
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

func server(t *testing.T, handler http.HandlerFunc) (*httptest.Server, native.Tracker) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	base, _ := url.Parse(srv.URL + "/")
	tracker, err := Driver.New(native.Config{Base: base, Settings: map[string]string{"username": "ana", "passkey": "PASSKEY"}, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return srv, tracker
}

func TestQueryMapsTorrents(t *testing.T) {
	var body map[string]any
	_, tracker := server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/download.php" {
			if r.URL.Query().Get("passkey") != "PASSKEY" {
				io.WriteString(w, "<html>login</html>")
				return
			}
			io.WriteString(w, "d4:infodee")
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/torrents" {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		json.NewDecoder(r.Body).Decode(&body)
		data, _ := os.ReadFile("testdata/torrents.json")
		w.Write(data)
	})
	page, err := tracker.Query(context.Background(), url.Values{"t": {"movie"}, "imdbid": {"1234567"}}, 100, 100)
	if err != nil {
		t.Fatal(err)
	}
	if body["username"] != "ana" || body["passkey"] != "PASSKEY" || body["page"] != float64(1) || body["limit"] != float64(100) ||
		body["imdb"].(map[string]any)["id"] != float64(1234567) {
		t.Fatalf("body = %v", body)
	}
	if page.Count != 3 || len(page.Releases) != 2 {
		t.Fatalf("page = %#v", page)
	}
	r := page.Releases[0]
	if r.Title != "Example.Film.2019.1080p.BluRay.DTS.x264-GRP" || r.Size != 9000000000 || !r.PublishedAt.Equal(time.Unix(1766000000, 0)) ||
		len(r.Categories) != 1 || r.Categories[0] != 2000 {
		t.Fatalf("release = %#v", r)
	}
	want := map[string]string{"seeders": "40", "peers": "42", "grabs": "120", "imdbid": "1234567",
		"infohash": "0123456789abcdef0123456789abcdef01234567", "downloadvolumefactor": "0", "uploadvolumefactor": "1", "tags": "internal,exclusive"}
	for name, value := range want {
		if r.Attributes[name] != value {
			t.Errorf("attribute %s = %q, want %q", name, r.Attributes[name], value)
		}
	}
	if page.Releases[1].Categories[0] != 5000 || page.Releases[1].Attributes["tvdbid"] != "9876" {
		t.Errorf("tv release = %#v", page.Releases[1])
	}
	if data, err := tracker.Fetch(context.Background(), r.Download); err != nil || string(data) != "d4:infodee" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
	var requestErr *acquisition.RequestError
	if _, err := tracker.Fetch(context.Background(), "https://evil.example/download.php"); !errors.As(err, &requestErr) || requestErr.Class != "definition" {
		t.Errorf("foreign host = %v", err)
	}
}

func TestBody(t *testing.T) {
	body, ok := Body(native.ParseCriteria(url.Values{"t": {"tvsearch"}, "tvdbid": {"9"}, "season": {"1"}, "ep": {"2"}}))
	tvdb := body["tvdb"].(map[string]int)
	if !ok || tvdb["id"] != 9 || tvdb["season"] != 1 || tvdb["episode"] != 2 || body["category"].([]int)[0] != 2 {
		t.Fatalf("tv body = %v", body)
	}
	if _, ok := Body(native.ParseCriteria(url.Values{"t": {"movie"}, "tmdbid": {"5"}})); ok {
		t.Fatal("tmdb-only query accepted")
	}
	if body, ok := Body(native.ParseCriteria(url.Values{"t": {"search"}})); !ok || len(body) != 0 {
		t.Fatalf("recent body = %v", body)
	}
}

func TestStatusesAreClassified(t *testing.T) {
	for status, class := range map[string]string{`{"status":5,"message":"Auth failed"}`: "auth", `{"status":1,"message":"Too many requests"}`: "rate_limited",
		`{"status":1,"message":"Failure"}`: "transient", `not json`: "definition"} {
		_, tracker := server(t, func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, status) })
		var requestErr *acquisition.RequestError
		if err := tracker.Test(context.Background()); !errors.As(err, &requestErr) || requestErr.Class != class {
			t.Errorf("%s: err = %v, want %s", status, err, class)
		}
	}
}
