package requestapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
)

// listFixture serves invented TMDb list pages: series 7000 is the harness
// catalog's "Series 0" (by an added TMDb external ID), 7010 is not in the
// catalog; movie 600 is not in the catalog.
type listFixture struct{ calls atomic.Int32 }

func (f *listFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls.Add(1)
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer "+discoveryToken {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.URL.Path {
	case "/3/trending/tv/week", "/3/discover/tv", "/3/tv/7000/related":
		_, _ = w.Write([]byte(`{"page":1,"total_pages":3,"results":[{"id":7000,"name":"Invented Harbour","first_air_date":"2019-04-02","overview":"Invented."},{"id":7010,"name":"Invented Orchard"}]}`))
	case "/3/movie/popular", "/3/movie/600/recommendations":
		_, _ = w.Write([]byte(`{"page":1,"total_pages":1,"results":[{"id":600,"title":"Invented Film","release_date":"2031-02-03"}]}`))
	case "/3/tv/7000/similar":
		_, _ = w.Write([]byte(`{"page":2,"total_pages":2,"results":[]}`))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestDiscoveryListsOverHTTP(t *testing.T) {
	tmdb := &listFixture{}
	server := httptest.NewServer(tmdb)
	t.Cleanup(server.Close)
	s := newRequestServer(t, store.DatabaseConfig{}, func(config *app.Config) { config.TMDbOrigin = server.URL })
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec
	if res := s.send(owner, "PUT", "/api/v1/metadata/credentials/tmdb/api-key", `{"secret":"`+discoveryToken+`"}`); res.StatusCode != 200 {
		t.Fatalf("TMDb credential: %d %s", res.StatusCode, res.body)
	}
	other := s.created(s.send(owner, "POST", "/api/v1/library-groups", `{"name":"Other","rootFolderIds":[]}`))
	alice := s.user(owner, "alice", "requester", "")
	carol := s.user(owner, "carol", "requester", other)

	// Series 0 carries TMDb ID 7000 and is placed in tv-hd by the Owner's request.
	now := time.Now().UTC()
	s.exec("INSERT INTO external_ids (created_at, updated_at, provider, namespace, value, state, entity_id) VALUES (?, ?, 'tmdb', 'tv', '7000', 'active', ?)",
		now, now, s.series[0][0])
	s.request(owner, s.series[0][0])

	page := func(who caller, path string) (gen.DiscoveryPage, []byte) {
		t.Helper()
		res := s.send(who, "GET", path, "")
		var body gen.DiscoveryPage
		if res.StatusCode != 200 || json.Unmarshal(res.body, &body) != nil {
			t.Fatalf("%s: %d %s", path, res.StatusCode, res.body)
		}
		return body, res.body
	}

	// Unscoped library:read sees status per slot (MET-102).
	got, _ := page(owner, "/api/v1/discover/lists/tv/trending")
	if got.LibraryStatus != gen.Included || got.TotalPages != 3 || len(got.Results) != 2 || got.Results[0].Library == nil ||
		got.Results[1].Library == nil || len(*got.Results[1].Library) != 0 {
		t.Fatalf("owner trending: %+v", got)
	}
	slots := *got.Results[0].Library
	if len(slots) != 1 || slots[0].SlotId != "tv-hd" || !slots[0].Monitored || slots[0].Status != gen.DiscoverySlotStatusStatusNone {
		t.Fatalf("series 0 slots: %+v", slots)
	}
	if got.Results[0].Year == nil || *got.Results[0].Year != 2019 || got.Results[0].Overview == nil {
		t.Fatalf("series 0 result: %+v", got.Results[0])
	}

	// Without library:read the status is withheld, whatever the scope.
	withheld, body := page(alice, "/api/v1/discover/lists/tv/trending")
	if withheld.LibraryStatus != gen.Withheld || withheld.Results[0].Library != nil {
		t.Fatalf("requester trending: %+v", withheld)
	}
	if _, again := page(carol, "/api/v1/discover/lists/tv/trending"); !bytes.Equal(again, body) {
		t.Fatalf("discovery depends on library scope: %s", again)
	}

	// Lists are cached per node: repeating them does not call TMDb (MET-101).
	calls := tmdb.calls.Load()
	page(alice, "/api/v1/discover/lists/tv/trending")
	if tmdb.calls.Load() != calls {
		t.Fatal("a cached list called TMDb again")
	}

	if got, _ := page(owner, "/api/v1/discover/lists/movie/popular"); len(got.Results) != 1 || got.Results[0].TmdbId != "600" ||
		got.Results[0].Library == nil || len(*got.Results[0].Library) != 0 {
		t.Fatalf("movies: %+v", got)
	}
	if got, _ := page(alice, "/api/v1/discover/tv?genres=18,35&networks=49&year=2019&sortBy=popularity.desc"); len(got.Results) != 2 {
		t.Fatalf("discover tv: %+v", got)
	}
	if got, _ := page(alice, "/api/v1/discover/movie/600/related/recommendations"); len(got.Results) != 1 {
		t.Fatalf("recommendations: %+v", got)
	}
	if got, _ := page(alice, "/api/v1/discover/tv/7000/related/similar?page=2"); got.Page != 2 || len(got.Results) != 0 {
		t.Fatalf("similar: %+v", got)
	}
	s.fails(s.send(alice, "GET", "/api/v1/discover/lists/tv/newest", ""), 400, "validation_failed")
	s.fails(s.send(caller{}, "GET", "/api/v1/discover/lists/movie/popular", ""), 401, "unauthenticated")
	s.fails(s.send(s.apiKey(alice, `"request:read"`), "GET", "/api/v1/discover/lists/movie/popular", ""), 403, "forbidden")
}
