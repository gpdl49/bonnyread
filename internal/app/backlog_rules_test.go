package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	entschedule "github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchledger"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvsearch"
)

func TestBacklogRulesAPI(t *testing.T) {
	checkPlatformEngines(t, checkBacklogRulesAPI)
}

func checkBacklogRulesAPI(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	ctx := t.Context()
	owner := cookieCredential(h.login())
	aired, second := "2021-01-03", "2021-01-10"
	series, _, err := tvcatalog.IngestTVSeries(ctx, h.core.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Second", Number: 2, AirDate: &second},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesURL := "/api/v1/tv/series/" + strconv.FormatInt(series.ID, 10)
	w := h.send(http.MethodGet, seriesURL, "", owner)
	h.expect(w, http.StatusOK, "")
	for _, episode := range decode[gen.TVSeriesDetails](t, w).Seasons[0].Episodes {
		h.expect(h.send(http.MethodPut, seriesURL+"/episodes/"+episode.Id+"/monitoring", `{"monitored":true}`, owner), http.StatusOK, "")
	}

	// Preview uses the scheduler's evaluator (DLD-114).
	w = h.send(http.MethodPost, "/api/v1/backlog-rules/preview", `{"name":"x","mediaKind":"tv"}`, owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.BacklogPreview](t, w); got.Total != 2 || got.Eligible != 2 || len(got.Candidates) != 2 ||
		got.Excluded.Wanted != 2 || got.Candidates[0].Item.Title != "Pilot" {
		t.Fatalf("preview = %+v", got)
	}
	filtered := `{"name":"x","filter":{"type":"group","match":"all","children":[{"type":"rule","field":"episode_number","operator":"gt","value":1}]}}`
	w = h.send(http.MethodPost, "/api/v1/backlog-rules/preview?limit=1", filtered, owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.BacklogPreview](t, w); got.Total != 1 || got.Excluded.Filter != 1 || got.Candidates[0].Item.Title != "Second" {
		t.Fatalf("filtered preview = %+v", got)
	}
	h.expect(h.send(http.MethodPost, "/api/v1/backlog-rules/preview",
		`{"name":"x","filter":{"type":"rule","field":"genres","operator":"contains","value":"Drama"}}`, owner),
		http.StatusUnprocessableEntity, "invalid_filter")
	h.expect(h.send(http.MethodPost, "/api/v1/backlog-rules", `{"name":"x","mediaKind":"movie","slot":"`+tv.MonitoringSlotID+`"}`, owner),
		http.StatusUnprocessableEntity, "validation_failed")

	// CRUD with ETags.
	w = h.send(http.MethodPost, "/api/v1/backlog-rules", `{"name":"TV backlog","mediaKind":"tv","reasons":["missing"],"batch":2}`, owner)
	h.expect(w, http.StatusCreated, "")
	rule := decode[gen.BacklogRule](t, w)
	if rule.Selector != "balanced_weighted" || rule.IntervalSeconds != 600 || rule.MinCycleSeconds != 604800 ||
		rule.PostReleaseGraceSeconds != 21600 || rule.ActiveDownloadCap != 3 || rule.Batch != 2 || rule.Cycle != 1 ||
		len(rule.Reasons) != 1 || w.Header().Get("ETag") == "" {
		t.Fatalf("created = %+v", rule)
	}
	h.expect(h.send(http.MethodPost, "/api/v1/backlog-rules", `{"name":"TV backlog"}`, owner), http.StatusConflict, "conflict")
	ruleURL := "/api/v1/backlog-rules/" + strconv.FormatInt(rule.Id, 10)
	etag := w.Header().Get("ETag")
	h.expect(h.sendIfMatch(http.MethodPut, ruleURL, `"stale"`, `{"name":"TV backlog"}`, owner), http.StatusPreconditionFailed, "precondition_failed")
	w = h.sendIfMatch(http.MethodPut, ruleURL, etag, `{"name":"TV backlog","selector":"oldest_search_first","filter":`+
		`{"type":"rule","field":"series_title","operator":"contains","value":"harbor"}}`, owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.BacklogRule](t, w); got.Selector != "oldest_search_first" || got.Filter == nil || got.MediaKind != nil ||
		len(got.Reasons) != 3 || got.Version != rule.Version+1 {
		t.Fatalf("replaced = %+v", got)
	}
	w = h.send(http.MethodGet, "/api/v1/backlog-rules", "", owner)
	h.expect(w, http.StatusOK, "")
	// The default rule ships with the schema (DLD-117); the created rule
	// follows it.
	if got := decode[gen.BacklogRuleList](t, w).Items; len(got) != 2 || got[0].Name != "Wanted items" || got[0].MediaKind != nil ||
		got[1].Filter == nil || *got[1].Filter.Field != "series_title" {
		t.Fatalf("list = %+v", got)
	}
	w = h.send(http.MethodGet, ruleURL, "", owner)
	h.expect(w, http.StatusOK, "")
	h.expect(h.sendIfMatch(http.MethodDelete, ruleURL, w.Header().Get("ETag"), "", owner), http.StatusNoContent, "")
	h.expect(h.send(http.MethodGet, ruleURL, "", owner), http.StatusNotFound, "not_found")
}

func TestBacklogSchedulerQueuesDispatchesAndCompletes(t *testing.T) {
	checkPlatformEngines(t, checkBacklogScheduler)
}

func checkBacklogScheduler(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	ctx := t.Context()
	owner := cookieCredential(h.login())
	aired, second := "2021-01-03", "2021-01-10"
	series, _, err := tvcatalog.IngestTVSeries(ctx, h.core.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Second", Number: 2, AirDate: &second},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesURL := "/api/v1/tv/series/" + strconv.FormatInt(series.ID, 10)
	w := h.send(http.MethodGet, seriesURL, "", owner)
	h.expect(w, http.StatusOK, "")
	for _, episode := range decode[gen.TVSeriesDetails](t, w).Seasons[0].Episodes {
		h.expect(h.send(http.MethodPut, seriesURL+"/episodes/"+episode.Id+"/monitoring", `{"monitored":true}`, owner), http.StatusOK, "")
	}
	closed := httptest.NewServer(nil)
	closed.Close()
	if err := h.core.store.Catalog.Indexer.Create().SetID(uuid.NewString()).SetName("Synthetic").SetDriver(indexer.DriverNewznab).
		SetBaseURL(closed.URL).SetMovieCategories([]int{2000}).SetTags([]string{}).SetSearchParameters(map[string][]string{}).
		SetLimits(acquisition.Limits{}).SetEnableRss(false).SetEnableInteractiveSearch(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}

	// Creating an enabled rule schedules it (PLT-046, DLD-117).
	w = h.send(http.MethodPost, "/api/v1/backlog-rules", `{"name":"TV","mediaKind":"tv","batch":1,"selector":"oldest_search_first"}`, owner)
	h.expect(w, http.StatusCreated, "")
	rule := decode[gen.BacklogRule](t, w)
	key := managed.BacklogRuleScheduleKey(rule.Id)
	if row, err := h.core.store.Catalog.Schedule.Query().Where(entschedule.ID(key)).Only(ctx); err != nil || row.Spec == "" {
		t.Fatalf("rule schedule = %+v, %v", row, err)
	}

	run := func() int {
		t.Helper()
		var n int
		if err := h.core.store.Transact(ctx, func(tx *store.Tx) (err error) {
			n, err = h.core.managed.RunBacklogRule(ctx, tx, rule.Id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	dispatch := func() int {
		t.Helper()
		var n int
		budgets, err := h.core.managed.SearchBudgets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.core.store.Transact(ctx, func(tx *store.Tx) (err error) {
			n, err = h.core.managed.DispatchSearchQueue(ctx, tx, budgets)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := run(); n != 1 {
		t.Fatalf("first run queued %d", n)
	}
	// The open intent is skipped, so the next run takes the other pair.
	if n := run(); n != 1 {
		t.Fatalf("second run queued %d", n)
	}
	if n := run(); n != 0 {
		t.Fatalf("third run queued %d", n)
	}

	// Without budget the intents wait for the reset and nothing starts
	// (DLD-112).
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	h.core.managed.SetBudgetForTest(func(context.Context, string, string) (int, time.Time, error) { return 0, reset, nil })
	if n := dispatch(); n != 0 {
		t.Fatalf("dispatched %d without budget", n)
	}
	intents := h.core.store.Catalog.SearchIntent.Query().Order(ent.Asc(searchintent.FieldID)).AllX(ctx)
	if len(intents) != 2 || intents[0].State != searchintent.StateQueued || intents[0].NotBefore == nil || !intents[0].NotBefore.Equal(reset) {
		t.Fatalf("intents after no budget = %+v", intents)
	}
	h.core.store.Catalog.SearchIntent.Update().ClearNotBefore().ExecX(ctx)
	h.core.managed.SetBudgetForTest(func(context.Context, string, string) (int, time.Time, error) { return -1, time.Time{}, nil })
	if n := dispatch(); n != 2 {
		t.Fatalf("dispatched %d", n)
	}
	intents = h.core.store.Catalog.SearchIntent.Query().Order(ent.Asc(searchintent.FieldID)).AllX(ctx)
	for _, intent := range intents {
		if intent.State != searchintent.StateDispatched || intent.SearchID == nil || intent.Lane != searchintent.LaneBacklog {
			t.Fatalf("dispatched intent = %+v", intent)
		}
	}
	if n := h.core.store.Catalog.SearchLedger.Query().CountX(ctx); n != 2 {
		t.Fatalf("ledger rows = %d", n)
	}
	// Finishing the TV searches sets the outcome (ACQ-090, DLD-118). The
	// harness does not run workers, so the job's finish step runs directly.
	for i, intent := range intents {
		status := tvsearch.StateSucceeded
		if i == 1 {
			status = tvsearch.StateFailed
		}
		if err := h.core.store.Transact(ctx, func(tx *store.Tx) error {
			return h.core.tvSearch().FinishEpisodeSearch(ctx, tx, *intent.SearchID, h.core.clock().Add(time.Hour), status, nil)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if done := h.core.store.Catalog.SearchIntent.Query().Where(searchintent.StateEQ(searchintent.StateDone)).CountX(ctx); done != 2 {
		t.Fatalf("intents = %+v", h.core.store.Catalog.SearchIntent.Query().AllX(ctx))
	}
	if row := h.core.store.Catalog.SearchLedger.Query().Where(searchledger.ItemIDEQ(intents[1].ItemID)).OnlyX(ctx); row.LastOutcome != "failed" {
		t.Fatalf("failed ledger = %+v", row)
	}
	for _, intent := range h.core.store.Catalog.SearchIntent.Query().AllX(ctx) {
		if intent.Outcome == nil || intent.DedupeKey != nil || intent.FinishedAt == nil {
			t.Fatalf("finished intent = %+v", intent)
		}
	}
	w = h.send(http.MethodGet, "/api/v1/search-queue?state=done&limit=1", "", owner)
	h.expect(w, http.StatusOK, "")
	if page := decode[gen.SearchIntentPage](t, w); len(page.Items) != 1 || page.Items[0].Outcome == nil || !page.NextCursor.IsSpecified() {
		t.Fatalf("queue page = %+v", page)
	}
	// Both pairs were searched in this cycle; the pool is exhausted but
	// min_cycle has not passed, so nothing more is queued (DLD-116).
	if n := run(); n != 0 {
		t.Fatalf("run after searches queued %d", n)
	}
	h.expect(h.send(http.MethodPost, "/api/v1/search-queue/acknowledgements",
		`{"itemId":"`+strconv.FormatInt(intents[0].ItemID, 10)+`","slot":"`+intents[0].SlotDefinitionID+`"}`, owner), http.StatusNoContent, "")
	h.expect(h.send(http.MethodPost, "/api/v1/search-queue/acknowledgements", `{"itemId":"999999","slot":"x"}`, owner),
		http.StatusNotFound, "not_found")

	// Disabling the rule removes its schedule.
	w = h.send(http.MethodGet, "/api/v1/backlog-rules/"+strconv.FormatInt(rule.Id, 10), "", owner)
	h.expect(h.sendIfMatch(http.MethodPut, "/api/v1/backlog-rules/"+strconv.FormatInt(rule.Id, 10), w.Header().Get("ETag"),
		`{"name":"TV","enabled":false}`, owner), http.StatusOK, "")
	if n := h.core.store.Catalog.Schedule.Query().Where(entschedule.ID(key)).CountX(ctx); n != 0 {
		t.Fatalf("disabled rule kept %d schedules", n)
	}
}
