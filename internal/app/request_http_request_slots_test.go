package app_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestMyRequestSlotsOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testMyRequestSlotsOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testMyRequestSlotsOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testMyRequestSlotsOverHTTP(t *testing.T, database store.DatabaseConfig) {
	s := newRequestServer(t, database)
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec // replies are checked against the served document
	alice := s.user(owner, "alice", "requester", "")
	mod := s.user(owner, "mod", "manager", "")
	carol := s.user(owner, "carol", "viewer", "")
	s.exec(`INSERT INTO slot_definitions (id, created_at, updated_at, name, media_kind, quality_family, score_domain, discriminator, default_for_requests, position)
		VALUES ('tv-uhd', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'TV UHD', 'tv', 'video', 'tv', 'tv-uhd', ?, 9)`, false)

	slots := func(who caller) []gen.RequestSlot {
		t.Helper()
		res := s.send(who, "GET", "/api/v1/users/me/request-slots/tv", "")
		if res.StatusCode != 200 {
			t.Fatalf("request slots: %d %s", res.StatusCode, res.body)
		}
		var out gen.RequestSlotList
		s.must(json.Unmarshal(res.body, &out))
		return out.Items
	}
	brief := func(items []gen.RequestSlot) []string {
		var out []string
		for _, slot := range items {
			mark := slot.Id
			if slot.Default {
				mark += "*"
			}
			if slot.AutoApprove {
				mark += "+"
			}
			out = append(out, mark)
		}
		return out
	}
	same := func(got []gen.RequestSlot, want ...string) {
		t.Helper()
		if b := brief(got); !slices.Equal(b, want) {
			t.Fatalf("slots %v, want %v", b, want)
		}
	}

	// IAM-069 defaults: a Requester may request in the default slot only, not
	// auto-approved; a Manager in every slot, auto-approved, default first.
	same(slots(alice), "tv-hd*")
	same(slots(mod), "tv-hd*+", "tv-uhd+")
	// Configured rights apply.
	if res := s.send(owner, "PUT", "/api/v1/slot-definitions/tv-uhd/request-rights", `{"requestableBy":["requester"],"autoApproveFor":["requester"]}`); res.StatusCode != 200 {
		t.Fatalf("put rights: %d %s", res.StatusCode, res.body)
	}
	same(slots(alice), "tv-hd*", "tv-uhd+")
	// No request:create for the kind is a missing permission.
	s.fails(s.send(carol, "GET", "/api/v1/users/me/request-slots/tv", ""), 403, "forbidden")
	s.fails(s.send(caller{}, "GET", "/api/v1/users/me/request-slots/tv", ""), 401, "unauthenticated")
}
