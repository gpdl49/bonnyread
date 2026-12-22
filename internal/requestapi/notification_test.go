package requestapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"

	wire "github.com/gpdl49/bonnyread/internal/httpapi/requestcontract"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/storetest"
)

// sinks is a local webhook receiver with one path for each connection.
type sinks struct {
	*requestServer
	http *httptest.Server
	mu   sync.Mutex
	got  map[string][]string
}

func newSinks(s *requestServer) *sinks {
	k := &sinks{requestServer: s, got: map[string][]string{}}
	k.http = httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		k.mu.Lock()
		defer k.mu.Unlock()
		k.got[r.URL.Path[1:]] = append(k.got[r.URL.Path[1:]], string(body))
	}))
	s.Cleanup(k.http.Close)
	return k
}

func (k *sinks) connect(owner caller, name, ownerID, filter string) {
	k.Helper()
	fields := ""
	if ownerID != "" {
		fields = `,"ownerUserId":"` + ownerID + `"`
	}
	k.created(k.send(owner, "POST", "/api/v1/notification-targets", fmt.Sprintf(
		`{"name":%q,"driver":"webhook","urls":["%s/%s"],"subscriptions":[{"eventPattern":"request.*"%s}]%s}`, name, k.http.URL, name, filter, fields)))
}

// received waits for every delivery, and checks who got the one event since the
// last call and that it says nothing but its request, state and reason.
func (k *sinks) received(request string, state wire.RequestFulfilmentState, reason wire.RequestFulfilmentReason, want ...string) {
	k.Helper()
	for deadline := time.Now().Add(30 * time.Second); k.count(`SELECT COUNT(*) FROM river_job WHERE kind IN ('alerts.tick', 'event:notify.route', 'notify.deliver') AND finalized_at IS NULL`) != 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			k.Fatal("notifications are still queued")
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	var names, ids []string
	for name, bodies := range k.got {
		names = append(names, name)
		if len(bodies) != 1 {
			k.Fatalf("%s received %d events", name, len(bodies))
		}
		var envelope struct {
			ID, Type string
			Subject  map[string]string
			Data     json.RawMessage
		}
		k.must(json.Unmarshal([]byte(bodies[0]), &envelope))
		var data map[string]any
		k.must(json.Unmarshal(envelope.Data, &data))
		if envelope.Type != "request.fulfilment_failed" || envelope.Subject["kind"] != "request" || envelope.Subject["id"] != request || envelope.Subject["slot"] != "tv-hd" ||
			len(data) != 3 || data["requestId"] != request || data["state"] != string(state) || data["reason"] != string(reason) {
			k.Fatalf("%s received %s", name, bodies[0])
		}
		if err := k.spec.Components.Schemas["NotificationRequestFulfilmentData"].Value.VisitJSON(data); err != nil {
			k.Fatal(err)
		}
		if strings.Contains(bodies[0], k.library) || strings.Contains(bodies[0], "tv-library") || strings.Contains(bodies[0], "Series ") {
			k.Fatalf("the event names the library: %s", bodies[0])
		}
		ids = append(ids, envelope.ID)
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) || len(slices.Compact(ids)) > 1 {
		k.Fatalf("event reached %v, want %v", names, want)
	}
	k.got = map[string][]string{}
}

// stream replays the change stream of a principal for a moment.
func (s *requestServer) stream(who caller) string {
	s.Helper()
	ctx, cancel := context.WithTimeout(s.Context(), 1500*time.Millisecond)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "GET", s.http.URL+requestMount+"/api/v1/events", nil)
	s.must(err)
	r.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: who.cookie})
	r.Header.Set("Last-Event-ID", "0")
	res, err := s.http.Client().Do(r)
	s.must(err)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body) // Ends at the timeout.
	if res.StatusCode != 200 || !strings.Contains(string(body), "retry:") {
		s.Fatalf("stream: %d %s", res.StatusCode, body)
	}
	return string(body)
}

func TestRequestNotificationsOverHTTP(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testRequestNotificationsOverHTTP(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { testRequestNotificationsOverHTTP(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

func testRequestNotificationsOverHTTP(t *testing.T, database store.DatabaseConfig) {
	s := newRequestServer(t, database)
	owner := s.login("owner")
	spec, err := openapi3.NewLoader().LoadFromData(s.send(owner, "GET", "/api/v1/openapi.json", "").body)
	s.must(err)
	s.spec = spec
	group := func(name, roots string) string {
		return s.created(s.send(owner, "POST", "/api/v1/library-groups", `{"name":"`+name+`","rootFolderIds":[`+roots+`]}`))
	}
	tv, other := group("TV", `"tv-library"`), group("Other", "")
	alice, bob := s.user(owner, "alice", "requester", ""), s.user(owner, "bob", "requester", "")
	mod := s.user(owner, "mod", "manager", "")
	tvMod, otherMod := s.user(owner, "tv-mod", "manager", tv), s.user(owner, "other-mod", "manager", other)

	k := newSinks(s)
	k.connect(owner, "system", "", "")
	k.connect(owner, "errors", "", `,"filter":{"minSeverity":"error"}`)
	k.connect(owner, "alice", alice.id, "")
	k.connect(owner, "bob", bob.id, "")
	k.connect(owner, "mod", mod.id, "")
	k.connect(owner, "mod-own", mod.id, `,"filter":{"ownOnly":true}`)
	k.connect(owner, "tv-mod", tvMod.id, "")
	k.connect(owner, "other-mod", otherMod.id, "")

	// The series is placed by its first season, so the second is in TV's scope.
	first, tag := s.request(alice, s.series[0][1])
	s.ok(s.act(mod, first.Id, "approve", tag, ""), 200)
	deferred := func(entity string) string {
		t.Helper()
		row, tag := s.request(alice, entity)
		s.must(os.Rename(s.library, s.library+"-offline"))
		s.ok(s.act(mod, row.Id, "approve", tag, ""), 200)
		s.runJob(row.Id, "scheduled")
		s.progress(alice, row.Id, wire.Waiting, wire.StorageUnavailable)
		s.must(os.Rename(s.library+"-offline", s.library))
		return row.Id
	}
	placed := deferred(s.series[0][2])
	k.received(placed, "", "") // Waiting reaches nobody.

	catalog := func(entity, state string) {
		s.exec("UPDATE entities SET catalog_state = ? WHERE id = ?", state, entity)
	}
	catalog(s.series[0][2], "tombstoned")
	for range 3 {
		s.runJob(placed, "scheduled")
	}
	k.received(placed, wire.Blocked, wire.CatalogRemoved, "system", "alice", "mod", "tv-mod")

	// Its library moves to the other group, and then the job is given up.
	s.exec("UPDATE library_group_members SET library_group_id = ? WHERE root_folder_id = 'tv-library'", other)
	discard := func(request string) {
		job, _, _ := s.job(request)
		s.exec("UPDATE river_job SET state = 'discarded', attempt = max_attempts, finalized_at = CURRENT_TIMESTAMP WHERE id = ?", job)
	}
	tick := func() {
		s.exec("INSERT INTO river_job (kind, args, max_attempts, queue) VALUES ('alerts.tick', '{}', 3, 'notifications')")
	}
	discard(placed)
	tick()
	k.received(placed, wire.Stopped, wire.JobDiscarded, "system", "errors", "alice", "mod", "other-mod")
	tick()
	k.received(placed, "", "")

	// A retry succeeds without another event.
	catalog(s.series[0][2], "complete")
	s.ok(s.act(mod, placed, "retry", s.progress(mod, placed, wire.Stopped, wire.JobDiscarded), ""), 200)
	s.runJob(placed, "completed")
	tick()
	k.received(placed, "", "")

	// An unplaced series is in no library group.
	unplaced := deferred(s.series[6][1])
	catalog(s.series[6][1], "tombstoned")
	s.runJob(unplaced, "scheduled")
	k.received(unplaced, wire.Blocked, wire.CatalogRemoved, "system", "alice", "mod")

	// A withdrawal before the next look leaves nothing to report.
	discard(unplaced)
	s.ok(s.act(alice, unplaced, "withdraw", s.progress(alice, unplaced, wire.Stopped, wire.JobDiscarded), ""), 200)
	tick()
	k.received(unplaced, "", "")

	// The events are for connections. The change stream has no scope for them.
	for _, who := range []caller{owner, mod, otherMod} {
		if body := s.stream(who); strings.Contains(body, "request.") {
			t.Fatalf("the change stream shows a request: %s", body)
		}
	}
}
