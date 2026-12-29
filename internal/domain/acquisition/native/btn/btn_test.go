package btn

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

type call struct {
	Method string `json:"method"`
	Params []any  `json:"params"`
}

func server(t *testing.T, fixture string, calls *[]call) (*httptest.Server, native.Tracker) {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/torrents.php" {
			if r.URL.Query().Get("torrent_pass") != "PASSKEY" {
				_, _ = io.WriteString(w, "<html>login</html>")
				return
			}
			_, _ = io.WriteString(w, "d8:announce0:e")
			return
		}
		var c call
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Errorf("request body: %v", err)
		}
		*calls = append(*calls, c)
		data, err := os.ReadFile("testdata/" + fixture)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(strings.ReplaceAll(string(data), "{{server}}", srv.URL)))
	}))
	t.Cleanup(srv.Close)
	base, _ := url.Parse(srv.URL + "/")
	tracker, err := Driver.New(native.Config{Base: base, Settings: map[string]string{"apikey": "KEY"}, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	return srv, tracker
}

func TestQueryMapsTorrents(t *testing.T) {
	var calls []call
	_, tracker := server(t, "get_torrents.json", &calls)
	page, err := tracker.Query(context.Background(), url.Values{"t": {"tvsearch"}, "tvdbid": {"123456"}, "season": {"1"}, "ep": {"2"}}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Method != "getTorrents" || len(calls[0].Params) != 4 || calls[0].Params[0] != "KEY" {
		t.Fatalf("calls = %#v", calls)
	}
	filters := calls[0].Params[1].(map[string]any)
	if filters["Tvdb"] != "123456" || filters["Category"] != "Episode" || filters["Name"] != "S01E02" {
		t.Fatalf("filters = %#v", filters)
	}
	if page.Count != 2 || page.Total == nil || *page.Total != 2 || len(page.Releases) != 2 {
		t.Fatalf("page = %#v", page)
	}
	r := page.Releases[0]
	if r.Title != "Example.Show.S01E02.1080p.WEB-DL.H.264-GRP" || r.Size != 1500000000 ||
		!r.PublishedAt.Equal(time.Unix(1766000000, 0)) || r.GUID != site+"/torrents.php?id=501&torrentid=1001" {
		t.Fatalf("release = %#v", r)
	}
	if len(r.Categories) != 2 || r.Categories[1] != 5040 {
		t.Fatalf("categories = %v", r.Categories)
	}
	want := map[string]string{"seeders": "30", "peers": "32", "grabs": "12", "tvdbid": "123456", "imdbid": "7654321",
		"infohash": "abcdef0123456789abcdef0123456789abcdef01", "tags": "scene", "downloadvolumefactor": "1", "uploadvolumefactor": "1"}
	for name, value := range want {
		if r.Attributes[name] != value {
			t.Errorf("attribute %s = %q, want %q", name, r.Attributes[name], value)
		}
	}
	if _, ok := r.Attributes["tvrageid"]; ok {
		t.Error("zero tvrage id kept")
	}
	if page.Releases[1].Categories[1] != 5030 {
		t.Errorf("SD category = %v", page.Releases[1].Categories)
	}
	data, err := tracker.Fetch(context.Background(), r.Download)
	if err != nil || string(data) != "d8:announce0:e" {
		t.Fatalf("fetch = %q, %v", data, err)
	}
}

func TestQueryEmptyArray(t *testing.T) {
	var calls []call
	_, tracker := server(t, "empty.json", &calls)
	page, err := tracker.Query(context.Background(), url.Values{"t": {"search"}}, 0, 100)
	if err != nil || page.Count != 0 || len(page.Releases) != 0 {
		t.Fatalf("page = %#v, %v", page, err)
	}
	if filters := calls[0].Params[1].(map[string]any); len(filters) != 0 {
		t.Fatalf("recent filters = %v", filters)
	}
}

func TestErrorsAreClassified(t *testing.T) {
	for fixture, class := range map[string]string{"invalid_key.json": "auth", "call_limit.json": "rate_limited"} {
		var calls []call
		_, tracker := server(t, fixture, &calls)
		_, err := tracker.Query(context.Background(), url.Values{"t": {"search"}, "q": {"x"}}, 0, 100)
		var requestErr *acquisition.RequestError
		if !errors.As(err, &requestErr) || requestErr.Class != class {
			t.Errorf("%s: err = %v, want %s", fixture, err, class)
		}
		if class == "rate_limited" && requestErr.RetryAt.IsZero() {
			t.Error("rate limit without retry time")
		}
	}
}

func TestTestCallsUserInfo(t *testing.T) {
	var calls []call
	_, tracker := server(t, "user_info.json", &calls)
	if err := tracker.Test(context.Background()); err != nil || calls[0].Method != "userInfo" {
		t.Fatalf("test = %v, calls %#v", err, calls)
	}
}

func TestFetchRejectsOtherHostsAndLoginPages(t *testing.T) {
	var calls []call
	srv, tracker := server(t, "user_info.json", &calls)
	var requestErr *acquisition.RequestError
	if _, err := tracker.Fetch(context.Background(), "https://example.com/x.torrent"); !errors.As(err, &requestErr) || requestErr.Class != "definition" {
		t.Errorf("foreign host err = %v", err)
	}
	if _, err := tracker.Fetch(context.Background(), srv.URL+"/torrents.php?torrent_pass=WRONG"); !errors.As(err, &requestErr) || requestErr.Class != "auth" {
		t.Errorf("login page err = %v", err)
	}
}

func TestFilters(t *testing.T) {
	cases := []struct {
		values url.Values
		want   map[string]any
		ok     bool
	}{
		{url.Values{"t": {"movie"}, "q": {"x"}}, nil, false},
		{url.Values{"t": {"tvsearch"}, "q": {"Example Show"}, "season": {"2"}}, map[string]any{"Search": "Example%Show", "Category": "Season", "Name": "Season 2"}, true},
		{url.Values{"t": {"tvsearch"}, "tvdbid": {"9"}, "season": {"2024"}, "ep": {"03/07"}}, map[string]any{"Tvdb": "9", "Category": "Episode", "Name": "2024.03.07"}, true},
	}
	for _, c := range cases {
		got, ok := Filters(native.ParseCriteria(c.values))
		if ok != c.ok || len(got) != len(c.want) {
			t.Errorf("%v: got %v %v", c.values, got, ok)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%v: %s = %v, want %v", c.values, k, got[k], v)
			}
		}
	}
}

func TestSettingsValidation(t *testing.T) {
	if err := Driver.Validate(map[string]string{}); err == nil {
		t.Error("missing API key accepted")
	}
	if err := Driver.Validate(map[string]string{"apikey": "x", "other": "y"}); err == nil {
		t.Error("unknown setting accepted")
	}
}
