package requestapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/httpapi/discoverycontract"
	wire "github.com/gpdl49/bonnyread/internal/httpapi/requestcontract"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/storetest"
)

// discoveryToken is a synthetic TMDb read token.
const discoveryToken = "synthetic-tmdb-discovery-token"

// tmdbFixture is a TMDb v3 fake. Its documents are invented, shaped like the
// API reference: TMDb series 7000+n carries TVDB ID 900+n, which the harness
// catalog holds as "Series n"; 7010 maps to a TVDB series absent from the
// catalog; 7020 has neither a TVDB nor an IMDb ID.
type tmdbFixture struct {
	mu     sync.Mutex
	calls  int
	leaked bool
}

func (f *tmdbFixture) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *tmdbFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls++
	f.leaked = f.leaked || strings.Contains(r.URL.RawQuery, discoveryToken)
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+discoveryToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"success":false,"status_code":7,"status_message":"Invalid API key."}`))
		return
	}
	switch id, detail := strings.CutPrefix(r.URL.Path, "/3/tv/"); {
	case r.URL.Path == "/3/search/tv":
		if r.URL.Query().Get("query") == "throttled" {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"success":false,"status_code":25}`))
			return
		}
		_, _ = w.Write([]byte(`{"page":1,"total_pages":1,"total_results":5,"results":[
			{"id":7000,"name":"Invented Harbour","first_air_date":"2019-04-02"},
			{"id":7000,"name":"Invented Harbour (duplicate)","first_air_date":"2019-04-02"},
			{"id":7030,"name":"   ","first_air_date":"2020-01-01"},
			{"id":7010,"name":"Invented Orchard","first_air_date":"2021-09-10"},
			{"id":7020,"name":"Invented Lighthouse","first_air_date":""}]}`))
	case detail:
		n, err := strconv.ParseInt(id, 10, 64)
		var tvdb int64
		switch {
		case err != nil:
		case n >= 7000 && n <= 7006:
			tvdb = 900 + n - 7000
		case n == 7010:
			tvdb = 99999
		case n == 7020:
		default:
			err = fmt.Errorf("unknown")
		}
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"success":false,"status_code":34}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":%d,"name":"Invented %d","external_ids":{"imdb_id":null,"tvdb_id":%d},"images":{"posters":[]},"content_ratings":{"results":[]}}`, n, n, tvdb)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"success":false,"status_code":34}`))
	}
}

func TestRequestDiscoveryOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testRequestDiscoveryOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testRequestDiscoveryOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testRequestDiscoveryOverHTTP(t *testing.T, database store.DatabaseConfig) {
	tmdb := &tmdbFixture{}
	tmdbServer := httptest.NewServer(tmdb)
	t.Cleanup(tmdbServer.Close)
	// Every mapping here comes from TMDb's tvdb_id, so TheTVDB is never asked.
	tvdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("TheTVDB was called: %s", r.URL.Path)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(tvdbServer.Close)
	s := newRequestServer(t, database, func(config *app.Config) {
		config.TMDbOrigin, config.TVDBOrigin = tmdbServer.URL, tvdbServer.URL
	})
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec

	const search = "/api/v1/discover/tv/search?q="
	path := func(tmdbID, slot string) string {
		return "/api/v1/discover/tv/" + tmdbID + "/request-target?slotId=" + slot
	}
	group := func(name, roots string) string {
		return s.created(s.send(owner, "POST", "/api/v1/library-groups", `{"name":"`+name+`","rootFolderIds":[`+roots+`]}`))
	}
	tv, other := group("TV", `"tv-library"`), group("Other", "")
	alice := s.user(owner, "alice", "requester", "")
	carol, dave := s.user(owner, "carol", "requester", other), s.user(owner, "dave", "requester", tv)
	vera := s.user(owner, "vera", "viewer", "")

	resolve := func(who caller, tmdbID, slot string) (discoverycontract.TVRequestTarget, []byte) {
		t.Helper()
		res := s.send(who, "GET", path(tmdbID, slot), "")
		var body discoverycontract.TVRequestTarget
		if res.StatusCode != 200 || json.Unmarshal(res.body, &body) != nil || body.TmdbId != tmdbID || body.SlotId != slot {
			t.Fatalf("request target %s: %d %s", tmdbID, res.StatusCode, res.body)
		}
		// Only the TMDb ID may differ between two answers that reveal nothing.
		return body, bytes.Replace(res.body, []byte(`"tmdbId":"`+tmdbID+`"`), []byte(`"tmdbId":"*"`), 1)
	}

	// Without a TMDb credential nothing is sent upstream.
	s.fails(s.send(caller{}, "GET", search+"invented", ""), 401, "unauthenticated")
	s.fails(s.send(alice, "GET", search+"invented", ""), 502, "upstream_auth_failed")
	s.fails(s.send(alice, "GET", path("7000", "tv-hd"), ""), 502, "upstream_auth_failed")
	if tmdb.count() != 0 {
		t.Fatalf("TMDb was called %d times without a credential", tmdb.count())
	}
	if res := s.send(owner, "PUT", "/api/v1/metadata/credentials/tmdb/api-key", `{"secret":"`+discoveryToken+`"}`); res.StatusCode != 200 {
		t.Fatalf("TMDb credential: %d %s", res.StatusCode, res.body)
	}

	// A Requester finds titles without library:read. Results carry TMDb data
	// only, deduplicated and without blank names.
	res := s.send(alice, "GET", search+"invented", "")
	var found discoverycontract.TVDiscoveryResults
	s.must(json.Unmarshal(res.body, &found))
	if first := found.Results; res.StatusCode != 200 || len(first) != 3 || first[0].TmdbId != "7000" || first[0].Title != "Invented Harbour" || first[0].Year == nil || *first[0].Year != 2019 ||
		found.Results[1].TmdbId != "7010" || found.Results[2].TmdbId != "7020" || found.Results[2].Year != nil {
		t.Fatalf("search: %d %s", res.StatusCode, res.body)
	}
	if again := s.send(carol, "GET", search+"invented", ""); !bytes.Equal(again.body, res.body) {
		t.Fatalf("search depends on library scope: %s", again.body)
	}
	s.fails(s.send(alice, "GET", "/api/v1/metadata/tv/search?q=invented", ""), 403, "forbidden")
	s.fails(s.send(alice, "GET", "/api/v1/tv/series", ""), 403, "forbidden")
	s.fails(s.send(alice, "GET", "/api/v1/tv/series/"+s.series[1][0], ""), 403, "forbidden")

	// An unscoped Requester gets the catalog IDs of an unplaced series, and
	// creation accepts exactly that handoff.
	got, _ := resolve(alice, "7001", "tv-hd")
	if got.Status != discoverycontract.Requestable || got.Target == nil || got.Target.EntityId != s.series[1][0] || got.Target.Title != "Series 1" ||
		len(got.Target.Seasons) != 2 || got.Target.Seasons[0].EntityId != s.series[1][1] || got.Target.Seasons[0].Number != 1 || got.Target.Seasons[1].EntityId != s.series[1][2] {
		t.Fatalf("handoff: %+v", got)
	}
	handoff := fmt.Sprintf(`{"target":{"entityId":%q,"childEntityIds":[%q]},"slotId":%q,"preset":"all","searchOnFulfil":false}`,
		got.Target.EntityId, got.Target.Seasons[0].EntityId, got.SlotId)
	if created := s.ok(s.send(alice, "POST", "/api/v1/requests", handoff), 201); created.Status != wire.Pending || created.RequestedBy != alice.id {
		t.Fatalf("created from handoff: %+v", created)
	}

	// The Owner's auto-approved request places series 0 in the TV group.
	before := s.count("SELECT COUNT(*) FROM title_slots WHERE root_folder_id = 'tv-library'")
	s.request(owner, s.series[0][0])
	if s.count("SELECT COUNT(*) FROM title_slots WHERE root_folder_id = 'tv-library'") != before+1 {
		t.Fatal("series 0 was not placed")
	}

	// A Requester of another library group cannot tell a series placed in a
	// hidden group, or an unplaced one, from one that is not in the catalog.
	absent, hidden := resolve(carol, "7010", "tv-hd")
	if absent.Status != discoverycontract.NotInCatalog || absent.Target != nil {
		t.Fatalf("absent: %+v", absent)
	}
	for _, id := range []string{"7000", "7001"} {
		if _, body := resolve(carol, id, "tv-hd"); !bytes.Equal(body, hidden) {
			t.Fatalf("hidden series %s: %s, absent: %s", id, body, hidden)
		}
	}
	s.fails(s.send(carol, "POST", "/api/v1/requests", target(s.series[0][0])), 404, "not_found")
	// A Requester of the TV group sees series 0 but not the unplaced one,
	// which creation would also refuse.
	if got, _ := resolve(dave, "7000", "tv-hd"); got.Status != discoverycontract.Requestable || got.Target.EntityId != s.series[0][0] {
		t.Fatalf("TV group: %+v", got)
	}
	if _, body := resolve(dave, "7001", "tv-hd"); !bytes.Equal(body, hidden) {
		t.Fatalf("unplaced series for a group-scoped Requester: %s", body)
	}
	s.fails(s.send(dave, "POST", "/api/v1/requests", target(s.series[1][0])), 404, "not_found")

	// Without a TVDB mapping, an administrator must pick; nothing is stored.
	if got, _ := resolve(alice, "7020", "tv-hd"); got.Status != discoverycontract.SelectionRequired || got.Target != nil {
		t.Fatalf("unresolved: %+v", got)
	}

	// Slot rights apply only after scope: a slot that no longer admits
	// Requesters is reported to Requesters in scope, and hidden from others.
	s.exec("UPDATE slot_definitions SET default_for_requests = ? WHERE id = 'tv-hd'", false)
	if got, _ := resolve(alice, "7002", "tv-hd"); got.Status != discoverycontract.SlotNotRequestable || got.Target != nil {
		t.Fatalf("slot rights: %+v", got)
	}
	if _, body := resolve(carol, "7000", "tv-hd"); !bytes.Equal(body, hidden) {
		t.Fatalf("slot rights revealed a hidden series: %s", body)
	}
	s.exec("UPDATE slot_definitions SET default_for_requests = ? WHERE id = 'tv-hd'", true)

	// Unknown slots and TMDb series.
	calls := tmdb.count()
	s.fails(s.send(alice, "GET", path("7000", "no-such-slot"), ""), 404, "not_found")
	if tmdb.count() != calls {
		t.Fatal("an unknown slot reached TMDb")
	}
	s.fails(s.send(alice, "GET", path("7999", "tv-hd"), ""), 404, "not_found")
	s.fails(s.send(alice, "GET", path("07000", "tv-hd"), ""), 400, "validation_failed")

	// A Viewer may discover but not hand off, and that denial is audited.
	if res := s.send(vera, "GET", search+"invented", ""); res.StatusCode != 200 {
		t.Fatalf("viewer search: %d %s", res.StatusCode, res.body)
	}
	denials := `SELECT COUNT(*) FROM audit_events WHERE operation_id = 'getTVRequestTarget' AND outcome = 'denied' AND action = 'request:create' AND actor_user_id = ?`
	s.fails(s.send(vera, "GET", path("7000", "tv-hd"), ""), 403, "forbidden")
	if s.count(denials, vera.id) != 1 {
		t.Fatal("the hand-off denial was not audited")
	}
	// A credential capped below discover:read is refused at the route.
	s.fails(s.send(s.apiKey(alice, `"request:read"`), "GET", search+"invented", ""), 403, "forbidden")

	// Upstream throttling is reported without credential values, which only
	// ever travel in the Authorization header.
	throttled := s.send(alice, "GET", search+"throttled", "")
	s.fails(throttled, 503, "provider_unavailable")
	if bytes.Contains(throttled.body, []byte(discoveryToken)) || tmdb.leaked {
		t.Fatal("the TMDb credential leaked")
	}
}
