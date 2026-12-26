package app

import (
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
)

func TestIndexerRateBudgetsKeepUsageAndPrune(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		app := &App{store: openPlatformStore(t, ctx, t.TempDir(), database)}
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Budget fixture", Driver: "newznab",
			BaseUrl: "http://127.0.0.1:1", Limits: &gen.IndexerLimits{QueryWindow: "day", GrabWindow: "day"}})
		if err != nil {
			t.Fatal(err)
		}
		indexer := app.store.Catalog.Indexer.GetX(ctx, row.Id.String())
		reserve := func(purpose string, allowed bool) {
			t.Helper()
			_, err := app.reserveIndexerRequest(ctx, indexer, purpose)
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
		if _, err := app.rateLimiter().Prune(ctx, time.Time{}); err != nil {
			t.Fatal(err)
		}
		if kept == 0 || rows() != 0 {
			t.Fatalf("usage rows before pruning %d, after %d", kept, rows())
		}
	})
}
