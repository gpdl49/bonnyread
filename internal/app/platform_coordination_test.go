package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func openPlatformStore(t *testing.T, ctx context.Context, dir string, config store.DatabaseConfig) *store.Store {
	t.Helper()
	db, err := store.OpenConfigured(ctx, dir, config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func openPlatformPeer(t *testing.T, ctx context.Context, dir string, config store.DatabaseConfig) *store.Store {
	t.Helper()
	if config.IsPostgres() {
		return openPlatformStore(t, ctx, t.TempDir(), config)
	}
	db := storetest.SQLitePeer(t, dir)
	// SQLite permits a single running server. The peer exercises its database
	// coordination through a second connection without starting another server.
	return &store.Store{
		State:   &store.State{DB: db},
		Catalog: ent.NewClient(ent.Driver(entsql.OpenDB(dialect.SQLite, db))),
	}
}

func TestPlatformConcurrentWorkflowDedupe(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		dir := t.TempDir()
		one := &App{store: openPlatformStore(t, ctx, dir, config)}
		two := &App{store: openPlatformPeer(t, ctx, dir, config)}
		for _, node := range []*App{one, two} {
			workers := river.NewWorkers()
			river.AddWorker(workers, &worker{app: node})
			if err := node.store.ConfigureQueue(workers); err != nil {
				t.Fatal(err)
			}
		}

		type enqueueResult struct {
			job *rivertype.JobRow
			err error
		}
		start := make(chan struct{})
		results := make(chan enqueueResult, 2)
		args := workflow.Args{Action: "observe", ItemID: 1, Target: "same download", Owner: "owner"}
		for _, node := range []*App{one, two} {
			go func() {
				<-start
				var job *rivertype.JobRow
				err := node.store.Transact(ctx, func(tx *store.Tx) error {
					var err error
					job, err = node.enqueue(ctx, tx, args, time.Hour)
					return err
				})
				results <- enqueueResult{job, err}
			}()
		}
		close(start)
		a, b := <-results, <-results
		if a.err != nil || b.err != nil {
			t.Fatalf("concurrent enqueues: %v, %v", a.err, b.err)
		}
		if a.job.ID != b.job.ID {
			t.Fatalf("concurrent enqueues returned distinct job IDs %d and %d", a.job.ID, b.job.ID)
		}
		jobs, err := one.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(args.Kind()))
		if err != nil || len(jobs.Jobs) != 1 || jobs.Jobs[0].ID != a.job.ID ||
			jobs.Jobs[0].State != rivertype.JobStateScheduled {
			t.Fatalf("expected one persisted scheduled job: %+v, %v", jobs, err)
		}
		count, err := two.store.Catalog.Event.Query().Where(event.TopicEQ("jobs")).Count(ctx)
		if err != nil || count != 1 {
			t.Fatalf("peer saw %d job events, want 1 (err=%v)", count, err)
		}
	})
}

// indexerCoordinationApp wires the audited indexer API without starting an app.
func indexerCoordinationApp(db *store.Store) *App {
	transact := identity.NewAuditTransaction(db, func(ctx context.Context) identity.AuditMeta {
		return identity.AuditMeta(httpapi.RequestMetaFrom(ctx))
	})
	app := &App{store: db, auditTransact: transact}
	app.setupManagedIndexers()
	return app
}

// TestPlatformIndexerScheduleHandover checks that indexer RSS polls run from
// the platform scheduler: an overdue schedule coalesces into one job, a peer
// leaves a future schedule alone, and a pending job absorbs a due run while
// the schedule still advances (PLT-046–050).
func TestPlatformIndexerScheduleHandover(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		dir := t.TempDir()
		one := indexerCoordinationApp(openPlatformStore(t, ctx, dir, config))
		two := one
		nodes := []*App{one}
		if config.IsPostgres() {
			two = indexerCoordinationApp(openPlatformPeer(t, ctx, dir, config))
			nodes = append(nodes, two)
		}
		for i, node := range nodes {
			workers := river.NewWorkers()
			river.AddWorker(workers, node.managed.RSSWorker())
			river.AddWorker(workers, node.managed.CapsWorker())
			if err := node.store.ConfigureQueue(workers); err != nil {
				t.Fatal(err)
			}
			node.scheduler = newScheduler(node.store, fmt.Sprintf("node-%d", i))
		}
		enabled := true
		row, tag, err := one.CreateIndexer(ctx, gen.IndexerCreate{
			Name: "Schedule fixture", Driver: "newznab", BaseUrl: "http://127.0.0.1:1", EnableRss: &enabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		key := managed.RSSScheduleKey(row.Id.String())
		nextRun := func(node *App) time.Time {
			t.Helper()
			got, err := node.store.Catalog.Schedule.Get(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			return time.UnixMilli(got.NextRunAtMs)
		}
		dispatch := func(node *App, due bool) {
			t.Helper()
			if due {
				if err := node.store.Catalog.Schedule.UpdateOneID(key).
					SetNextRunAtMs(time.Now().Add(-24 * time.Hour).UnixMilli()).Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := node.schedules().Dispatch(ctx); err != nil {
				t.Fatal(err)
			}
		}
		rssJob := func(node *App) int64 {
			t.Helper()
			jobs, err := node.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(managed.IndexerRSSArgs{}.Kind()))
			if err != nil || len(jobs.Jobs) != 1 {
				t.Fatalf("overdue schedule must coalesce to one RSS job: %+v, %v", jobs, err)
			}
			var args managed.IndexerRSSArgs
			if err := json.Unmarshal(jobs.Jobs[0].EncodedArgs, &args); err != nil || args.ID != row.Id.String() {
				t.Fatalf("RSS job args = %s, %v", jobs.Jobs[0].EncodedArgs, err)
			}
			return jobs.Jobs[0].ID
		}

		before := time.Now()
		dispatch(one, true)
		firstJob := rssJob(two)
		next := nextRun(two)
		if next.Before(before.Add(15*time.Minute)) || next.After(time.Now().Add(18*time.Minute)) {
			t.Fatalf("next poll %s outside the configured interval plus jitter from dispatch", next)
		}
		dispatch(two, false)
		if after := nextRun(one); !after.Equal(next) {
			t.Fatalf("peer moved a future schedule from %s to %s", next, after)
		}
		dispatch(two, true)
		if duplicate := rssJob(one); duplicate != firstJob {
			t.Fatalf("peer replaced the pending RSS job %d with %d", firstJob, duplicate)
		}
		if !nextRun(one).After(time.Now()) {
			t.Fatal("peer did not advance the due schedule when the pending job absorbed it")
		}

		// Disabling RSS removes the schedule; deleting the indexer removes
		// it with its owner.
		disabled := false
		if _, _, err := two.UpdateIndexer(ctx, row.Id.String(), tag, gen.IndexerUpdate{EnableRss: &disabled}); err != nil {
			t.Fatal(err)
		}
		if _, err := one.store.Catalog.Schedule.Get(ctx, key); !ent.IsNotFound(err) {
			t.Fatalf("disabled RSS kept its schedule: %v", err)
		}
	})
}

func TestPlatformIndexerCooldownAndReservedQuota(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		// The limiter compares slots to the context deadline, so use a fixed
		// past hour for bucket calculations and pass synthetic RetryAt values.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		dir := t.TempDir()
		one := indexerCoordinationApp(openPlatformStore(t, ctx, dir, config))
		two := indexerCoordinationApp(openPlatformPeer(t, ctx, dir, config))
		enabled, interval := true, 60
		row, _, err := one.CreateIndexer(ctx, gen.IndexerCreate{
			Name: "Rate fixture", Driver: "newznab", BaseUrl: "http://127.0.0.1:1",
			EnableRss: &enabled, RssIntervalMinutes: &interval,
			Limits: &gen.IndexerLimits{QueryLimit: 2, QueryWindow: "hour", MinIntervalSeconds: 2},
		})
		if err != nil {
			t.Fatal(err)
		}
		indexer, err := one.store.Catalog.Indexer.Get(ctx, row.Id.String())
		if err != nil {
			t.Fatal(err)
		}
		assertDenied := func(node *App, purpose, class string, earliest, latest time.Time) {
			t.Helper()
			_, err := node.managed.ReserveIndexerRequest(ctx, indexer, purpose)
			var denied *acquisition.RequestError
			if !errors.As(err, &denied) || denied.Class != class ||
				denied.RetryAt.Before(earliest) || denied.RetryAt.After(latest) {
				t.Fatalf("%s reservation error = %v, want %s between %s and %s", purpose, err, class, earliest, latest)
			}
		}
		start := time.Now()
		window := func() (time.Time, time.Time) { return start.Add(59 * time.Minute), start.Add(62 * time.Minute) }
		if _, err := one.managed.ReserveIndexerRequest(ctx, indexer, "interactive"); err != nil {
			t.Fatal(err)
		}
		earliest, latest := window()
		assertDenied(two, "interactive", "budget_denied", earliest, latest)

		until := time.Now().Add(5 * time.Second)
		limited := &acquisition.RequestError{Class: "rate_limited", RetryAt: until}
		if err := one.managed.IndexerRequest(ctx, indexer, "grab", func() error { return limited }); !errors.Is(err, limited) {
			t.Fatalf("rate limited request = %v", err)
		}
		if err := one.store.Transact(ctx, func(tx *store.Tx) error {
			state, err := managed.IndexerState(ctx, tx.Catalog, indexer.ID)
			if err != nil {
				return err
			}
			return one.managed.RecordIndexerOutcome(ctx, tx, state.ID, "search", limited)
		}); err != nil {
			t.Fatal(err)
		}
		for _, purpose := range []string{"rss", "grab"} {
			assertDenied(two, purpose, "rate_limited", until.Add(-time.Second), until.Add(time.Second))
		}
		time.Sleep(time.Until(until.Add(100 * time.Millisecond)))
		if _, err := two.managed.ReserveIndexerRequest(ctx, indexer, "rss"); err != nil {
			t.Fatalf("reserved RSS slot after cooldown: %v", err)
		}
		assertDenied(one, "rss", "budget_denied", earliest, latest)
	})
}
