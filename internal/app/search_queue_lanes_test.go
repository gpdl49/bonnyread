package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	entschedule "github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

// TestSearchQueueLanes covers the lanes that feed the search queue
// (DLD-110, DLD-111): search-on-add, "search now" and the backlog lane's
// budget class; the default backlog rule replaces the retired automatic
// movie search (DLD-117).
func TestSearchQueueLanes(t *testing.T) {
	checkPlatformEngines(t, checkSearchQueueLanes)
}

func checkSearchQueueLanes(t *testing.T, database store.DatabaseConfig) {
	server := httptest.NewUnstartedServer(nil)
	server.Config.Handler = fixture.HTTP(&url.URL{Scheme: "http", Host: server.Listener.Addr().String()}, "fixture-key")
	server.Start()
	t.Cleanup(server.Close)
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.IndexerOrigin, config.IndexerKey = server.URL, "fixture-key"
	})
	ctx := t.Context()
	owner := cookieCredential(h.login())

	if n := h.core.store.Catalog.Schedule.Query().Where(entschedule.ID(managed.RetiredAutomaticScheduleKey)).CountX(ctx); n != 0 {
		t.Fatalf("retired automatic schedule rows = %d", n)
	}
	rule := h.core.store.Catalog.BacklogRule.Query().OnlyX(ctx)
	if rule.Name != "Wanted items" || !rule.Enabled || rule.MediaKind != nil {
		t.Fatalf("default rule = %+v", rule)
	}
	if n := h.core.store.Catalog.Schedule.Query().Where(entschedule.ID(managed.BacklogRuleScheduleKey(rule.ID))).CountX(ctx); n != 1 {
		t.Fatalf("default rule schedules = %d", n)
	}

	closed := httptest.NewServer(nil)
	closed.Close()
	if err := h.core.store.Catalog.Indexer.Create().SetID(uuid.NewString()).SetName("Synthetic").SetDriver(indexer.DriverNewznab).
		SetBaseURL(closed.URL).SetMovieCategories([]int{2000}).SetTags([]string{}).SetSearchParameters(map[string][]string{}).
		SetLimits(acquisition.Limits{}).SetEnableRss(false).SetEnableAutoSearch(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}

	post := func(route, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := h.request(http.MethodPost, route, body, owner)
		r.Header.Set("Idempotency-Key", uuid.NewString())
		w := httptest.NewRecorder()
		h.handler.ServeHTTP(w, r)
		return w
	}

	// Search-on-add is opt-in (DOM-073) and queues an added-lane intent.
	w := post("/api/v1/items", `{"metadataId":"fixture:lantern-harbor","searchOnAdd":true}`)
	h.expect(w, http.StatusCreated, "")
	movie := decode[gen.Item](t, w)
	added := h.core.store.Catalog.SearchIntent.Query().OnlyX(ctx)
	if added.Lane != searchintent.LaneAdded || added.State != searchintent.StateQueued {
		t.Fatalf("added intent = %+v", added)
	}

	// "Search now" is a dispatched user-lane intent tied to its search.
	w = post("/api/v1/searches", `{"itemId":"`+movie.Id+`"}`)
	h.expect(w, http.StatusAccepted, "")
	var started struct{ SearchID string }
	if err := json.Unmarshal(w.Body.Bytes(), &started); err != nil {
		t.Fatal(err)
	}
	user := h.core.store.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(searchintent.LaneUser)).OnlyX(ctx)
	if user.State != searchintent.StateDispatched || user.SearchID == nil || *user.SearchID != started.SearchID {
		t.Fatalf("user intent = %+v", user)
	}

	// The added lane spends the automatic budget class and the backlog lane
	// the backlog one.
	var classes []string
	h.core.managed.SetBudgetForTest(func(_ context.Context, _ string, class string) (int, time.Time, error) {
		classes = append(classes, class)
		return -1, time.Time{}, nil
	})
	dispatch := func() {
		t.Helper()
		budgets, err := h.core.managed.SearchBudgets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := h.core.store.Transact(ctx, func(tx *store.Tx) (err error) {
			n, err = h.core.managed.DispatchSearchQueue(ctx, tx, budgets)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("dispatched %d", n)
		}
	}
	dispatch()
	if !slices.Contains(classes, "automatic") || !slices.Contains(classes, "backlog") {
		t.Fatalf("budget classes = %v", classes)
	}
	// A pair with an open intent queues no other; once those end, the
	// backlog lane can take it.
	h.core.store.Catalog.SearchIntent.Update().SetState(searchintent.StateDone).ClearDedupeKey().ExecX(ctx)
	if err := h.core.store.Transact(ctx, func(tx *store.Tx) error {
		n, err := h.core.managed.QueueItemSearch(ctx, tx, added.ItemID, searchintent.LaneBacklog, "missing", nil)
		if err == nil && n != 1 {
			t.Errorf("backlog intents queued = %d", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	dispatch()
	jobs, err := h.core.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(workflow.Args{}.Kind()))
	if err != nil {
		t.Fatal(err)
	}
	backlog := map[string]bool{}
	for _, job := range jobs.Jobs {
		var args workflow.Args
		if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
			t.Fatal(err)
		}
		if args.Action == "search" && args.Automatic {
			backlog[args.Target] = args.Backlog
		}
	}
	for _, lane := range []searchintent.Lane{searchintent.LaneAdded, searchintent.LaneBacklog} {
		intent := h.core.store.Catalog.SearchIntent.Query().Where(searchintent.LaneEQ(lane)).OnlyX(ctx)
		if intent.SearchID == nil {
			t.Fatalf("%s intent = %+v", lane, intent)
		}
		if got, ok := backlog[*intent.SearchID]; !ok || got != (lane == searchintent.LaneBacklog) {
			t.Fatalf("%s search job backlog = %v (queued %v)", lane, got, ok)
		}
	}
}
