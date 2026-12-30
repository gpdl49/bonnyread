package app_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestRequestAvailableDelivery(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testRequestAvailableDelivery(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testRequestAvailableDelivery(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testRequestAvailableDelivery(t *testing.T, db store.DatabaseConfig) {
	s := newRequestServer(t, db)
	k := newSinks(s)
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec
	s.must(s.db.QueryRowContext(s.Context(), "SELECT id FROM users WHERE username = 'owner'").Scan(&owner.id))
	alice := s.user(owner, "alice", "requester", "")
	bob := s.user(owner, "bob", "requester", "")
	preparer := s.user(owner, "preparer", "requester", "")
	manager := s.user(owner, "manager", "manager", "")

	for _, target := range []struct{ name, owner, pattern string }{
		{"system", "", "request.*"},
		{"owner", owner.id, "request.available"},
		{"alice", alice.id, "request.available"},
		{"bob", bob.id, "request.available"},
	} {
		// Management can configure the target, but delivery uses its owner's
		// permissions and the request's owner. The approving manager has no
		// subscription.
		fields := ""
		if target.owner != "" {
			fields = fmt.Sprintf(`,"ownerUserId":%q`, target.owner)
		}
		s.created(s.send(owner, "POST", "/api/v1/notification-targets", fmt.Sprintf(
			`{"name":%q,"driver":"webhook","urls":[%q],"subscriptions":[{"eventPattern":%q}]%s}`,
			target.name, k.http.URL+"/"+target.name, target.pattern, fields)))
	}

	season := s.series[0][1]
	aliceRequest, aliceTag := s.request(alice, season)
	bobRequest, bobTag := s.request(bob, season)
	prepare, prepareTag := s.request(preparer, season)
	s.ok(s.act(manager, prepare.Id, "approve", prepareTag, ""), 200)
	// Simulate content already present when Alice's and Bob's approvals run.
	s.exec(`UPDATE item_slots SET coverage = 'complete' WHERE item_id IN (SELECT id FROM items WHERE container_id = ?)`, season)
	s.exec("UPDATE users SET disabled = true WHERE id = ?", bob.id)
	s.ok(s.act(manager, aliceRequest.Id, "approve", aliceTag, ""), 200)
	s.ok(s.act(manager, bobRequest.Id, "approve", bobTag, ""), 200)

	for deadline := time.Now().Add(30 * time.Second); s.count(`SELECT COUNT(*) FROM river_job WHERE kind IN ('event:notify.route', 'notify.deliver') AND finalized_at IS NULL`) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("notifications are still queued")
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	available := 0
	for name, bodies := range k.got {
		for _, body := range bodies {
			var envelope contract.Envelope
			s.must(json.Unmarshal([]byte(body), &envelope))
			if envelope.Type != contract.RequestAvailable {
				continue
			}
			var data contract.RequestAvailabilityData
			s.must(json.Unmarshal(envelope.Data, &data))
			var payload map[string]any
			s.must(json.Unmarshal(envelope.Data, &payload))
			s.must(spec.Components.Schemas["NotificationRequestAvailabilityData"].Value.VisitJSON(payload))
			if name != "alice" || envelope.Subject.ID != aliceRequest.Id || envelope.Subject.Kind != "request" ||
				data.RequestID != aliceRequest.Id || data.Status != "complete" || data.SlotID != "tv-hd" {
				t.Fatalf("unexpected availability delivery to %s: %+v / %+v", name, envelope.Subject, data)
			}
			available++
		}
	}
	if sent := s.count("SELECT COUNT(*) FROM events WHERE type = ?", contract.RequestAvailable); sent != 2 || available != 1 {
		t.Fatalf("%d transactional notices and %d deliveries, want 2 and 1", sent, available)
	}
}
