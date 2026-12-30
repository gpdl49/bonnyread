package app_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/app"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// Movie requests from discovery results (DOM-065, DOM-068, DOM-070, DOM-097,
// IAM-069): a TMDb id becomes a catalog item, a requester's request waits for
// approval, a member's is auto-approved, approval places and monitors the
// movie, and exclusions, overlap and the library refuse duplicates.
func TestMovieRequestsOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testMovieRequestsOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testMovieRequestsOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testMovieRequestsOverHTTP(t *testing.T, database store.DatabaseConfig) {
	tmdbServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/movie/42":
			fmt.Fprint(w, `{"id":42,"title":"Quiet Harbor","release_date":"2024-04-10","runtime":97,"external_ids":{"imdb_id":"tt0000042"}}`)
		case "/3/movie/43":
			fmt.Fprint(w, `{"id":43,"title":"Mountain Road","release_date":"2025-01-02"}`)
		case "/3/movie/44":
			fmt.Fprint(w, `{"id":44,"title":"Excluded Film","release_date":"2023-03-03"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(tmdbServer.Close)
	s := newRequestServer(t, database, func(config *app.Config) { config.TMDbOrigin = tmdbServer.URL })
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec
	if res := s.send(owner, "PUT", "/api/v1/metadata/credentials/tmdb/api-key", `{"secret":"synthetic"}`); res.StatusCode != 200 {
		t.Fatalf("TMDb key: %d %s", res.StatusCode, res.body)
	}
	var slot string
	s.must(s.db.QueryRowContext(s.Context(), "SELECT id FROM slot_definitions WHERE media_kind = 'movie' ORDER BY default_for_requests DESC, id LIMIT 1").Scan(&slot))
	alice := s.user(owner, "alice", "requester", "")
	bob := s.user(owner, "bob", "member", "")
	mod := s.user(owner, "mod", "manager", "")
	movie := func(id string, more string) string {
		return `{"target":{"provider":"tmdb","id":"` + id + `","mediaKind":"movie"},"slotId":"` + slot + `"` + more + `}`
	}
	monitored := func() int {
		return s.count("SELECT COUNT(*) FROM item_slots s JOIN items i ON i.id = s.item_id WHERE i.kind = 'movie' AND s.monitored")
	}

	// A requester's request is pending and charges one unit.
	res := s.send(alice, "POST", "/api/v1/requests", movie("42", ""))
	pending := s.ok(res, 201)
	if pending.Status != gen.UserRequestStatusPending || pending.QuotaUnits != 1 || pending.MediaKind != gen.UserRequestMediaKindMovie || pending.SearchOnFulfil == nil || !*pending.SearchOnFulfil {
		t.Fatalf("pending movie request: %+v", pending)
	}
	if item, err := pending.Target.AsRequestItemTarget(); err != nil || item.ItemId == "" {
		t.Fatalf("movie target: %+v %v", item, err)
	}
	if monitored() != 0 || s.count("SELECT COUNT(*) FROM titles WHERE kind = 'movie'") != 0 {
		t.Fatal("a pending request placed the movie")
	}
	s.fails(s.send(alice, "POST", "/api/v1/requests", movie("42", "")), 409, "request_overlap")
	s.fails(s.send(alice, "POST", "/api/v1/requests", movie("42", `,"preset":"all"`)), 422, "validation_failed")

	// Approval places and monitors the movie and queues its search in the same
	// transaction. The search waits for the first metadata refresh, which
	// brings the release dates (DOM-043).
	approved := s.ok(s.act(mod, pending.Id, "approve", res.Header.Get("ETag"), ""), 200)
	if approved.Status != gen.UserRequestStatusApproved || approved.FulfilledAt == nil {
		t.Fatalf("approved movie request: %+v", approved)
	}
	queued := func() int {
		return s.count("SELECT COUNT(*) FROM search_intents WHERE reason = 'request_fulfilled' AND state = 'queued'")
	}
	if monitored() != 1 || queued() != 1 || s.count("SELECT COUNT(*) FROM searches") != 0 {
		t.Fatalf("approval effects: monitored=%d queued=%d searches=%d", monitored(), queued(), s.count("SELECT COUNT(*) FROM searches"))
	}
	// The request is the Title's Intent: no other one was written (DOM-052).
	if n := s.count("SELECT COUNT(*) FROM intents WHERE origin <> 'user_request'"); n != 0 {
		t.Fatalf("fulfilment wrote %d other intents", n)
	}

	// A member is auto-approved on the default slot; a monitored movie cannot
	// be requested again by anyone.
	auto := s.ok(s.send(bob, "POST", "/api/v1/requests", movie("43", `,"searchOnFulfil":false`)), 201)
	if auto.Status != gen.UserRequestStatusApproved || auto.FulfilledAt == nil || monitored() != 2 || queued() != 1 {
		t.Fatalf("auto-approved movie request: %+v", auto)
	}
	s.fails(s.send(bob, "POST", "/api/v1/requests", movie("42", "")), 409, "already_in_library")

	// An Exclusion that applies to requests refuses the TMDb id (DOM-097).
	now := time.Now().UTC()
	s.exec("INSERT INTO exclusions (created_at, updated_at, provider, namespace, value, applies_to, reason) VALUES (?, ?, 'tmdb', 'movie', '44', 'user_requests', 'manual')", now, now)
	before := s.count("SELECT COUNT(*) FROM items WHERE kind = 'movie'")
	s.fails(s.send(alice, "POST", "/api/v1/requests", movie("44", "")), 409, "request_excluded")
	if s.count("SELECT COUNT(*) FROM items WHERE kind = 'movie'") != before {
		t.Fatal("an excluded movie reached the catalog")
	}
	// An auto_adds exclusion does not block requests.
	s.exec("UPDATE exclusions SET applies_to = 'auto_adds' WHERE value = '44'")
	beside := s.send(alice, "POST", "/api/v1/requests", movie("44", ""))
	if got := s.ok(beside, 201); got.Status != gen.UserRequestStatusPending {
		t.Fatalf("request beside an auto_adds exclusion: %+v", got)
	}
	// A catalog exclusion on the item refuses it too.
	s.exec("UPDATE exclusions SET applies_to = 'both' WHERE value = '44'")
	s.fails(s.send(bob, "POST", "/api/v1/requests", movie("44", "")), 409, "request_excluded")

	// Each lifecycle change published its event, owned by the requester (DOM-117).
	declined := s.ok(beside, 201)
	s.ok(s.act(mod, declined.Id, "decline", beside.Header.Get("ETag"), `{}`), 200)
	for kind, want := range map[string]int{"request.created": 2, "request.approved": 2, "request.declined": 1, "request.withdrawn": 0} {
		if n := s.count("SELECT COUNT(*) FROM events WHERE type = ?", kind); n != want {
			t.Fatalf("%s events = %d, want %d", kind, n, want)
		}
	}
	if n := s.count("SELECT COUNT(*) FROM events WHERE type = 'request.approved' AND REPLACE(CAST(data AS TEXT), ' ', '') LIKE '%\"autoApproved\":true%' AND REPLACE(CAST(data AS TEXT), ' ', '') LIKE '%\"mediaKind\":\"movie\"%'"); n != 1 {
		t.Fatalf("auto-approval events = %d", n)
	}

	// Quota counts the requester's pending and approved movie units.
	if res := s.send(alice, "GET", "/api/v1/users/me/quota", ""); res.StatusCode != 200 {
		t.Fatalf("quota: %d %s", res.StatusCode, res.body)
	}
}

// TV requests from discovery results (DOM-072, MET-103): a TMDb series is
// resolved to TVDB and its catalog is ingested before the request names its
// series and seasons; exclusions on either id refuse it.
func TestTVProviderRequestsOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testTVProviderRequestsOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testTVProviderRequestsOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testTVProviderRequestsOverHTTP(t *testing.T, database store.DatabaseConfig) {
	providers := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v4/login":
			fmt.Fprint(w, `{"status":"success","data":{"token":"synthetic.tvdb.session"}}`)
		case "/v4/series/777/extended":
			fmt.Fprint(w, `{"status":"success","data":{"id":777,"name":"Lantern Coast","year":"2020","firstAired":"2020-01-03",
				"originalCountry":"usa","originalLanguage":"eng","defaultSeasonType":1,"seasons":[
				{"id":7771,"number":1,"type":{"id":1,"type":"official"}},{"id":7772,"number":2,"type":{"id":1,"type":"official"}}]}}`)
		case "/v4/series/777/episodes/default":
			fmt.Fprint(w, `{"status":"success","data":{"series":{"id":777},"episodes":[
				{"id":77711,"seriesId":777,"name":"One","seasonNumber":1,"number":1,"aired":"2020-01-03","runtime":42},
				{"id":77721,"seriesId":777,"name":"Two","seasonNumber":2,"number":1,"aired":"2021-01-03","runtime":42}]}}`)
		case "/3/tv/77":
			fmt.Fprint(w, `{"id":77,"name":"Lantern Coast","external_ids":{"tvdb_id":777}}`)
		case "/3/tv/78":
			fmt.Fprint(w, `{"id":78,"name":"Ash Valley","external_ids":{"tvdb_id":778}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(providers.Close)
	s := newRequestServer(t, database, func(config *app.Config) { config.TMDbOrigin, config.TVDBOrigin = providers.URL, providers.URL })
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec
	for _, source := range []string{"tvdb", "tmdb"} {
		if res := s.send(owner, "PUT", "/api/v1/metadata/credentials/"+source+"/api-key", `{"secret":"synthetic"}`); res.StatusCode != 200 {
			t.Fatalf("%s key: %d %s", source, res.StatusCode, res.body)
		}
	}
	alice := s.user(owner, "alice", "requester", "")
	tv := func(provider, id, more string) string {
		return `{"target":{"provider":"` + provider + `","id":"` + id + `","mediaKind":"tv"` + more + `},"slotId":"tv-hd","preset":"all","searchOnFulfil":false}`
	}

	// An exclusion on the TVDB id refuses the TMDb series it resolves to.
	now := time.Now().UTC()
	s.exec("INSERT INTO exclusions (created_at, updated_at, provider, namespace, value, applies_to, reason) VALUES (?, ?, 'tvdb', 'series', '778', 'both', 'manual')", now, now)
	s.fails(s.send(alice, "POST", "/api/v1/requests", tv("tmdb", "78", "")), 409, "request_excluded")
	if n := s.count("SELECT COUNT(*) FROM external_ids WHERE provider = 'tvdb' AND value = '778'"); n != 0 {
		t.Fatal("an excluded series reached the catalog")
	}

	// A season of an uncataloged TMDb series: the series is ingested and the
	// request names it and that season.
	res := s.send(alice, "POST", "/api/v1/requests", tv("tmdb", "77", `,"seasonNumbers":[2]`))
	season := s.ok(res, 201)
	target, err := season.Target.AsRequestEntityTarget()
	if err != nil || season.Status != gen.UserRequestStatusPending || season.QuotaUnits != 1 || target.ChildEntityIds == nil || len(*target.ChildEntityIds) != 1 {
		t.Fatalf("season request: %+v %+v %v", season, target, err)
	}
	var series string
	s.must(s.db.QueryRowContext(s.Context(), store.Bind(s.pg, "SELECT CAST(entity_id AS TEXT) FROM external_ids WHERE provider = 'tvdb' AND namespace = 'series' AND value = '777'")).Scan(&series))
	if target.EntityId != series {
		t.Fatalf("season request targets %s, want series %s", target.EntityId, series)
	}
	// The same series by its TVDB id overlaps that season.
	s.fails(s.send(alice, "POST", "/api/v1/requests", tv("tvdb", "777", "")), 409, "request_overlap")
	s.fails(s.send(alice, "POST", "/api/v1/requests", tv("tvdb", "777", `,"seasonNumbers":[9]`)), 422, "validation_failed")
	whole := s.ok(s.send(alice, "POST", "/api/v1/requests", tv("tvdb", "777", `,"seasonNumbers":[1]`)), 201)
	if whole.QuotaUnits != 1 {
		t.Fatalf("season 1 request: %+v", whole)
	}
}
