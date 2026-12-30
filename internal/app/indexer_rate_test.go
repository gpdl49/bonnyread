package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"errors"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func TestIndexerRateBudgetsKeepUsageAndPrune(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		db := openPlatformStore(t, ctx, t.TempDir(), database)
		app := &App{store: db, auditTransact: identity.NewAuditTransaction(db, httpapi.AuditMetadata)}
		app.setupManagedIndexers()
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Budget fixture", Driver: "newznab",
			BaseUrl: "http://127.0.0.1:1", Limits: &gen.IndexerLimits{QueryWindow: "day", GrabWindow: "day"}})
		if err != nil {
			t.Fatal(err)
		}
		indexer := app.store.Catalog.Indexer.GetX(ctx, row.Id.String())
		reserve := func(purpose string, allowed bool) {
			t.Helper()
			_, err := app.managed.ReserveIndexerRequest(ctx, indexer, purpose)
			var denied *acquisition.RequestError
			switch {
			case allowed && err != nil:
				t.Fatalf("%s: %v", purpose, err)
			case !allowed && (!errors.As(err, &denied) || denied.Class != "budget_denied"):
				t.Fatalf("%s = %v, want budget_denied", purpose, err)
			}
		}
		// Unlimited requests are counted, so a limit set later sees them, in
		// either window.
		reserve("interactive", true)
		reserve("automatic", true)
		for _, window := range []string{"hour", "day"} {
			limits := indexer.Limits
			limits.QueryLimit, limits.QueryWindow, limits.GrabLimit = 2, window, 1
			indexer = indexer.Update().SetLimits(limits).SaveX(ctx)
			reserve("interactive", false)
			reserve("rss", false)
		}
		// Grabs have their own budget.
		reserve("grab", true)
		reserve("grab", false)

		rows := func() (count int) {
			t.Helper()
			if err := app.store.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM rate_limit_usage").Scan(&count); err != nil {
				t.Fatal(err)
			}
			return count
		}
		kept := rows()
		if _, err := app.store.State.DB.ExecContext(ctx, "UPDATE rate_limit_usage SET bucket_start = bucket_start - 172800"); err != nil {
			t.Fatal(err)
		}
		// The platform.rate_limit_usage housekeeper.
		if _, err := app.managed.RateLimiter().Prune(ctx, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if kept == 0 || rows() != 0 {
			t.Fatalf("usage rows before pruning %d, after %d", kept, rows())
		}
	})
}

// TestIndexerBudgetClasses checks ACQ-066 and ACQ-068 with the OPN-004
// defaults: an interactive reserve of 25 %, backlog capped at half of what
// the reserves leave, Budget.Available per class, and the rate key going
// with a deleted indexer.
func TestIndexerBudgetClasses(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		db := openPlatformStore(t, ctx, t.TempDir(), database)
		app := &App{store: db, auditTransact: identity.NewAuditTransaction(db, httpapi.AuditMetadata)}
		app.setupManagedIndexers()
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Classes fixture", Driver: "newznab",
			BaseUrl: "http://127.0.0.1:1", Limits: &gen.IndexerLimits{QueryLimit: 8, QueryWindow: "hour", GrabLimit: 2, GrabWindow: "day"}})
		if err != nil {
			t.Fatal(err)
		}
		id := row.Id.String()
		indexer := app.store.Catalog.Indexer.GetX(ctx, id)
		available := func(class string) int {
			t.Helper()
			n, _, err := app.managed.IndexerBudget(ctx, id, class)
			if err != nil {
				t.Fatal(err)
			}
			return n
		}
		for class, want := range map[string]int{"interactive": 8, "automatic": 6, "backlog": 3, "grab": 2} {
			if got := available(class); got != want {
				t.Errorf("%s available %d, want %d", class, got, want)
			}
		}
		for range 3 {
			if _, err := app.managed.ReserveIndexerRequest(ctx, indexer, "backlog"); err != nil {
				t.Fatal(err)
			}
		}
		_, err = app.managed.ReserveIndexerRequest(ctx, indexer, "backlog")
		var denied *acquisition.RequestError
		if !errors.As(err, &denied) || denied.Class != "budget_denied" || denied.RetryAt.IsZero() {
			t.Fatalf("backlog beyond its share = %v", err)
		}
		if n, reset, _ := app.managed.IndexerBudget(ctx, id, "backlog"); n != 0 || reset.IsZero() {
			t.Fatalf("backlog budget %d, reset %v", n, reset)
		}
		// bonnyread_acquisition_budget_remaining reads the same classes (ACQ-070).
		budgets, err := app.managed.IndexerBudgets(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if budgets[metrics.BudgetKey{Indexer: id, Class: "backlog"}] != 0 || budgets[metrics.BudgetKey{Indexer: id, Class: "grab"}] != 2 ||
			budgets[metrics.BudgetKey{Indexer: id, Class: "interactive"}] != available("interactive") {
			t.Fatalf("cluster budgets = %v", budgets)
		}
		for range 3 {
			if _, err := app.managed.ReserveIndexerRequest(ctx, indexer, "automatic"); err != nil {
				t.Fatal(err)
			}
		}
		// Automatic work has used everything but the interactive reserve.
		if got := available("automatic"); got != 0 {
			t.Fatalf("automatic left %d", got)
		}
		if got := available("interactive"); got != 2 {
			t.Fatalf("interactive left %d, want the reserve of 2", got)
		}
		// Grabs ignore the query reserves.
		for range 2 {
			if _, err := app.managed.ReserveIndexerRequest(ctx, indexer, "grab"); err != nil {
				t.Fatal(err)
			}
		}

		if err := app.DeleteIndexer(ctx, id, managed.IndexerETag(app.store.Catalog.Indexer.GetX(ctx, id))); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"rate_limit_key", "rate_limit_usage"} {
			var n int
			if err := app.store.State.DB.QueryRowContext(ctx, store.Bind(app.store.IsPostgres(),
				"SELECT count(*) FROM "+table+" WHERE key = ?"), managed.IndexerRateKey(id)).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 0 {
				t.Errorf("%s keeps %d rows of the deleted indexer", table, n)
			}
		}
	})
}

// TestIndexerIRCStretchesRSS checks the ACQ-095 hook: while the IRC facet is
// ok the RSS interval is ×4, and leaving ok restores it and enqueues a
// catch-up poll at high priority. A restart keeps the stretched interval.
func TestIndexerIRCStretchesRSS(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		config := rootFolderTestConfig(t, false)
		config.Database = database
		app := openTestApp(t, config)
		enabled := true
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "IRC fixture", Driver: "newznab",
			BaseUrl: "http://127.0.0.1:1", EnableRss: &enabled})
		if err != nil {
			t.Fatal(err)
		}
		id := row.Id.String()
		spec := func() string {
			t.Helper()
			return app.store.Catalog.Schedule.GetX(ctx, managed.RSSScheduleKey(id)).Spec
		}
		base := spec()
		if err := app.managed.SetIndexerIRCHealth(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		stretched := spec()
		if stretched == base {
			t.Fatalf("RSS interval %s not stretched while IRC is ok", stretched)
		}
		// Boot re-syncs every indexer's schedule from its stored facet.
		if err := app.setupSchedules(ctx); err != nil {
			t.Fatal(err)
		}
		if spec() != stretched {
			t.Fatalf("boot reset the stretched interval to %s", spec())
		}
		if err := app.managed.SetIndexerIRCHealth(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		if spec() != base {
			t.Fatalf("RSS interval %s after IRC left ok, want %s", spec(), base)
		}
		var priority int
		if err := app.store.State.DB.QueryRowContext(ctx, store.Bind(app.store.IsPostgres(),
			"SELECT priority FROM river_job WHERE kind = ? ORDER BY id DESC LIMIT 1"), managed.IndexerRSSArgs{}.Kind()).Scan(&priority); err != nil {
			t.Fatalf("no catch-up poll: %v", err)
		}
		if priority != 2 {
			t.Fatalf("catch-up priority %d, want high (2)", priority)
		}
	})
}

// TestIndexerRequestMetric checks bonnyread_acquisition_requests_total and
// _request_seconds labels (ACQ-117).
func TestIndexerRequestMetric(t *testing.T) {
	labels := func(facet, class, outcome string) map[string]string {
		return map[string]string{"indexer": "metric-idx", "facet": facet, "class": class, "outcome": outcome}
	}
	managed.ObserveIndexerRequest("metric-idx", "rss", nil, time.Second)
	managed.ObserveIndexerRequest("metric-idx", "racing", &acquisition.RequestError{Class: "auth"}, time.Second)
	managed.ObserveIndexerRequest("metric-idx", "interactive", errors.New("connection reset"), time.Second)
	for _, want := range []map[string]string{
		labels("rss", "none", "ok"), labels("grab", "auth", "failed"), labels("search", "transient", "failed"),
	} {
		if got := seriestest.Value("bonnyread_acquisition_requests_total", want); got != 1 {
			t.Errorf("%v = %v, want 1", want, got)
		}
	}
	if got := seriestest.Value("bonnyread_acquisition_request_seconds", map[string]string{"indexer": "metric-idx", "facet": "rss"}); got != 1 {
		t.Errorf("request seconds samples = %v", got)
	}
}

func TestIndexerBackgroundLeavesInteractiveReserve(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		db := openPlatformStore(t, ctx, t.TempDir(), database)
		app := &App{store: db, auditTransact: identity.NewAuditTransaction(db, httpapi.AuditMetadata)}
		app.setupManagedIndexers()
		enabled, interval := true, 60
		config, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Background reserve fixture", Driver: "newznab",
			BaseUrl: "http://127.0.0.1:1", EnableRss: &enabled, RssIntervalMinutes: &interval,
			Limits: &gen.IndexerLimits{QueryLimit: 20, QueryWindow: "hour", GrabLimit: 2, GrabWindow: "hour"}})
		if err != nil {
			t.Fatal(err)
		}
		row := app.store.Catalog.Indexer.GetX(ctx, config.Id.String())
		reserve := (20*acquisition.DefaultInteractiveReservePercent + 99) / 100
		take := func(class string, n int) {
			t.Helper()
			for range n {
				if _, err := app.managed.ReserveIndexerRequest(ctx, row, class); err != nil {
					t.Fatalf("reserve %s: %v", class, err)
				}
			}
		}
		take("automatic", 20-reserve-1)
		take("rss", 1)
		take("grab", 2)
		for _, class := range []string{"automatic", "rss", "backlog", "grab"} {
			_, err := app.managed.ReserveIndexerRequest(ctx, row, class)
			var denied *acquisition.RequestError
			if !errors.As(err, &denied) || denied.Class != "budget_denied" {
				t.Fatalf("%s reservation = %v", class, err)
			}
		}
		take("interactive", reserve)
	})
}
