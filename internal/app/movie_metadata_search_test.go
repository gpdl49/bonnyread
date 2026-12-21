package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestSearchMovieMetadata(t *testing.T) {
	const token = "synthetic-tmdb-search-token"
	const upstreamDetail = "synthetic provider error detail"
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/3/search/movie" || r.URL.Query().Get("page") != "1" ||
			r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("unexpected TMDb search request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Query().Get("query") {
		case "North & South":
			fmt.Fprint(w, `{"page":1,"total_pages":5,"results":[
				{"id":42,"title":"North & South","release_date":"2007-05-20"},
				{"id":43,"title":"North & South"}, {"id":0,"title":"Invalid ID"}, {"id":44,"title":" "}
			]}`)
		case "Empty":
			fmt.Fprint(w, `{"page":1,"total_pages":0,"results":[]}`)
		case "Rejected":
			http.Error(w, upstreamDetail, http.StatusUnauthorized)
		case "Unavailable":
			http.Error(w, upstreamDetail, http.StatusServiceUnavailable)
		default:
			t.Error("TMDb received an unexpected search query")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(provider.Close)

	h := openIdentityApp(t, func(config *Config) { config.TMDbOrigin = provider.URL })
	owner := h.login()
	f := &scopeFixture{identityHarness: h, owner: owner}
	_, musicViewer := f.scopedUser("music-viewer", `{"role":"viewer","kinds":["music"]}`)
	_, movieViewer := f.scopedUser("movie-viewer", `{"role":"viewer","kinds":["movie"]}`)
	const route = "/api/v1/metadata/movies/search"
	search := func(query string, cookie *http.Cookie) *httptest.ResponseRecorder {
		return f.call(http.MethodGet, route+"?q="+url.QueryEscape(query), "", cookie)
	}
	query := "  North & South "
	h.expect(search(query, nil), http.StatusUnauthorized, "unauthenticated")
	h.expect(search(query, musicViewer), http.StatusForbidden, "forbidden")
	h.expect(f.call(http.MethodGet, route, "", owner), http.StatusBadRequest, "validation_failed")
	h.expect(search("  ", owner), http.StatusBadRequest, "validation_failed")
	h.expect(search(strings.Repeat("中", 201), owner), http.StatusBadRequest, "validation_failed")
	h.expect(search(query, movieViewer), http.StatusBadGateway, "upstream_auth_failed")
	if got := calls.Load(); got != 0 {
		t.Fatalf("TMDb received %d calls before a valid, authorised, configured search", got)
	}
	h.expect(f.call(http.MethodPut, "/api/v1/metadata/credentials/tmdb/api-key", `{"secret":"`+token+`"}`, owner), http.StatusOK, "")
	w := search(query, movieViewer)
	h.expect(w, http.StatusOK, "")
	results := decode[gen.MovieMetadataResults](t, w).Results
	if len(results) != 2 || results[0].MetadataId != "tmdb:42" || results[0].Title != "North & South" ||
		results[0].Year == nil || *results[0].Year != 2007 || results[1].MetadataId != "tmdb:43" || results[1].Year != nil {
		t.Fatalf("unexpected search results: %+v", results)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("TMDb received %d calls for one valid search, want 1", got)
	}
	empty := search("Empty", owner)
	h.expect(empty, http.StatusOK, "")
	if results := decode[gen.MovieMetadataResults](t, empty).Results; results == nil || len(results) != 0 {
		t.Fatalf("expected an empty results array, got %+v", results)
	}
	for _, test := range []struct {
		query  string
		status int
		code   string
	}{
		{"Rejected", http.StatusBadGateway, "upstream_auth_failed"},
		{"Unavailable", http.StatusServiceUnavailable, "provider_unavailable"},
	} {
		w := search(test.query, owner)
		h.expect(w, test.status, test.code)
		if strings.Contains(w.Body.String(), upstreamDetail) || strings.Contains(w.Body.String(), token) {
			t.Fatal("search failure exposed upstream detail or credentials")
		}
	}
}
