package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/store/ent/indexerschedule"
	"github.com/gpdl49/bonnyread/internal/store/storetest"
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
		args := workArgs{Action: "observe", MovieID: 1, Target: "same download", Owner: "owner"}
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

type holdScheduledRSS struct {
	river.WorkerDefaults[indexerRSSArgs]
}

func (*holdScheduledRSS) Work(context.Context, *river.Job[indexerRSSArgs]) error {
	return river.JobSnooze(time.Hour)
}

func TestPlatformIndexerScheduleHandover(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		dir := t.TempDir()
		one := &App{store: openPlatformStore(t, ctx, dir, config)}
		two := one
		nodes := []*App{one}
		if config.IsPostgres() {
			two = &App{store: openPlatformPeer(t, ctx, dir, config)}
			nodes = append(nodes, two)
		}
		for _, node := range nodes {
			workers := river.NewWorkers()
			river.AddWorker(workers, &indexerDispatchWorker{app: node})
			// Keep the dispatched job pending without any upstream requests.
			river.AddWorker(workers, &holdScheduledRSS{})
			if err := node.store.ConfigureQueue(workers); err != nil {
				t.Fatal(err)
			}
		}
		enabled := true
		row, _, err := one.CreateIndexer(ctx, gen.IndexerCreate{
			Name: "Schedule fixture", Driver: "newznab", BaseUrl: "http://127.0.0.1:1", EnableRss: &enabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		schedule := func(node *App) *ent.IndexerSchedule {
			t.Helper()
			row, err := node.store.Catalog.IndexerSchedule.Query().Where(indexerschedule.IndexerIDEQ(row.Id.String())).Only(ctx)
			if err != nil {
				t.Fatal(err)
			}
			return row
		}
		dispatch := func(node *App, due bool) {
			t.Helper()
			if due {
				if err := schedule(node).Update().SetNextAt(time.Now().Add(-24 * time.Hour)).Exec(ctx); err != nil {
					t.Fatal(err)
				}
			}
			job, err := node.store.Queue.Insert(ctx, indexerDispatchArgs{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := node.store.Queue.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() {
				stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := node.store.Queue.StopAndCancel(stop); err != nil {
					t.Error(err)
				}
			}()
			waitUntil(t, ctx, func() bool {
				got, err := node.store.Queue.JobGet(ctx, job.Job.ID)
				return err == nil && got.State == rivertype.JobStateCompleted
			})
		}
		rssJob := func(node *App) int64 {
			t.Helper()
			jobs, err := node.store.Queue.JobList(ctx, river.NewJobListParams().Kinds(indexerRSSArgs{}.Kind()))
			if err != nil || len(jobs.Jobs) != 1 {
				t.Fatalf("overdue schedule must coalesce to one RSS job: %+v, %v", jobs, err)
			}
			return jobs.Jobs[0].ID
		}

		before := time.Now()
		dispatch(one, true)
		firstJob := rssJob(two)
		next := schedule(two).NextAt
		if next.Before(before.Add(15*time.Minute)) || next.After(time.Now().Add(18*time.Minute)) {
			t.Fatalf("next poll %s outside the configured interval plus jitter from dispatch", next)
		}
		dispatch(two, false)
		if after := schedule(one).NextAt; !after.Equal(next) {
			t.Fatalf("peer moved a future schedule from %s to %s", next, after)
		}
		dispatch(two, true)
		if duplicate := rssJob(one); duplicate != firstJob {
			t.Fatalf("peer replaced the pending RSS job %d with %d", firstJob, duplicate)
		}
		if !schedule(one).NextAt.After(time.Now()) {
			t.Fatal("peer did not advance the due schedule when the pending job absorbed it")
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
		one := &App{store: openPlatformStore(t, ctx, dir, config)}
		two := &App{store: openPlatformPeer(t, ctx, dir, config)}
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
			_, err := node.reserveIndexerRequest(ctx, indexer, purpose)
			var denied *acquisition.RequestError
			if !errors.As(err, &denied) || denied.Class != class ||
				denied.RetryAt.Before(earliest) || denied.RetryAt.After(latest) {
				t.Fatalf("%s reservation error = %v, want %s between %s and %s", purpose, err, class, earliest, latest)
			}
		}
		start := time.Now()
		window := func() (time.Time, time.Time) { return start.Add(59 * time.Minute), start.Add(62 * time.Minute) }
		if _, err := one.reserveIndexerRequest(ctx, indexer, "interactive"); err != nil {
			t.Fatal(err)
		}
		earliest, latest := window()
		assertDenied(two, "interactive", "budget_denied", earliest, latest)

		until := time.Now().Add(5 * time.Second)
		limited := &acquisition.RequestError{Class: "rate_limited", RetryAt: until}
		if err := one.indexerRequest(ctx, indexer, "grab", func() error { return limited }); !errors.Is(err, limited) {
			t.Fatalf("rate limited request = %v", err)
		}
		if err := one.store.Transact(ctx, func(tx *store.Tx) error {
			state, err := indexerState(ctx, tx.Catalog, indexer.ID)
			if err != nil {
				return err
			}
			return one.recordIndexerOutcome(ctx, tx, state.ID, "search", limited)
		}); err != nil {
			t.Fatal(err)
		}
		for _, purpose := range []string{"rss", "grab"} {
			assertDenied(two, purpose, "rate_limited", until.Add(-time.Second), until.Add(time.Second))
		}
		time.Sleep(time.Until(until.Add(100 * time.Millisecond)))
		if _, err := two.reserveIndexerRequest(ctx, indexer, "rss"); err != nil {
			t.Fatalf("reserved RSS slot after cooldown: %v", err)
		}
		assertDenied(one, "rss", "budget_denied", earliest, latest)
	})
}
