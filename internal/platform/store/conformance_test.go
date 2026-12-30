package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riverdatabasesql"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/search"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

type conformanceJob struct {
	Target string `json:"target"`
}

// conformanceDeadline bounds a whole conformance test. It is a safety net,
// not a measured limit: a loaded -race runner (parallel packages, browser
// tests) has exceeded 10 s here while the assertions still held.
const conformanceDeadline = time.Minute

func (conformanceJob) Kind() string { return "sqlite_conformance" }

type conformanceWorker struct {
	river.WorkerDefaults[conformanceJob]
	run     func(context.Context, *river.Job[conformanceJob]) error
	timeout time.Duration
	retryAt time.Time
}

func (worker *conformanceWorker) Work(ctx context.Context, job *river.Job[conformanceJob]) error {
	return worker.run(ctx, job)
}

func (worker *conformanceWorker) Timeout(*river.Job[conformanceJob]) time.Duration {
	return worker.timeout
}

func (worker *conformanceWorker) NextRetry(*river.Job[conformanceJob]) time.Time {
	return worker.retryAt
}

func openConformanceStore(t *testing.T, ctx context.Context, dir string, worker *conformanceWorker) *Store {
	t.Helper()
	return openConformanceStoreConfig(t, ctx, dir, worker, DatabaseConfig{})
}

func openConformanceStoreConfig(t *testing.T, ctx context.Context, dir string, worker *conformanceWorker, config DatabaseConfig) *Store {
	t.Helper()
	db, err := OpenConfigured(ctx, dir, config, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	workers := river.NewWorkers()
	if worker == nil {
		worker = &conformanceWorker{}
	}
	river.AddWorker(workers, worker)
	if err := db.ConfigureQueue(workers); err != nil {
		t.Fatal(err)
	}
	return db
}

func startConformanceQueue(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	if err := db.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := db.Queue.StopAndCancel(stop); err != nil {
			t.Error(err)
		}
	})
}

func claimConformanceJob(t *testing.T, ctx context.Context, db *Store) *river.Job[conformanceJob] {
	t.Helper()
	// Run River's real claim statement directly so the test controls when
	// attempts are handed out, without River also finalizing them.
	jobs, err := claimAvailableConformanceJobs(ctx, db.State.DB, db.IsPostgres(), "conformance")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Fatalf("claimed %d jobs, want 1", len(jobs))
	}
	return &river.Job[conformanceJob]{JobRow: jobs[0]}
}

func claimAvailableConformanceJobs(ctx context.Context, db *sql.DB, postgres bool, node string) ([]*rivertype.JobRow, error) {
	var driver riverdriver.Driver[*sql.Tx] = riversqlite.New(db)
	if postgres {
		driver = riverdatabasesql.New(db)
	}
	now := time.Now().UTC().Add(time.Second)
	result, err := driver.GetExecutor().JobGetAvailable(ctx, &riverdriver.JobGetAvailableParams{
		ClientID: node, Queue: river.QueueDefault, MaxToLock: 1, MaxAttemptedBy: 5, Now: &now,
	})
	if err != nil {
		return nil, err
	}
	return result.Jobs, nil
}

func checkCompetingClaims(t *testing.T, config DatabaseConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), conformanceDeadline)
	defer cancel()
	dir := t.TempDir()
	one := openConformanceStoreConfig(t, ctx, dir, nil, config)
	var peer *sql.DB
	if config.IsPostgres() {
		peer = openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config).State.DB
	} else {
		peer = storetest.SQLitePeer(t, dir)
	}

	inserted, err := one.Queue.Insert(ctx, conformanceJob{Target: "claim once"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	type claimResult struct {
		node string
		jobs []*rivertype.JobRow
		err  error
	}
	start := make(chan struct{})
	results := make(chan claimResult, 2)
	for i, db := range []*sql.DB{one.State.DB, peer} {
		go func() {
			node := []string{"node-a", "node-b"}[i]
			<-start
			jobs, err := claimAvailableConformanceJobs(ctx, db, config.IsPostgres(), node)
			results <- claimResult{node, jobs, err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	for _, result := range []claimResult{first, second} {
		if result.err != nil {
			t.Fatalf("%s claim: %v", result.node, result.err)
		}
	}
	if len(first.jobs) == 0 {
		first, second = second, first
	}
	if len(first.jobs) != 1 || len(second.jobs) != 0 {
		t.Fatalf("claims returned %d and %d jobs, want exactly one winner", len(first.jobs), len(second.jobs))
	}
	job := first.jobs[0]
	if job.ID != inserted.Job.ID || job.Attempt != 1 || job.State != rivertype.JobStateRunning ||
		!slices.Equal(job.AttemptedBy, []string{first.node}) {
		t.Fatalf("invalid claim from %s: %+v", first.node, job)
	}
	saved, err := one.Queue.JobGet(ctx, inserted.Job.ID)
	if err != nil || saved.Attempt != 1 || saved.State != rivertype.JobStateRunning ||
		!slices.Equal(saved.AttemptedBy, []string{first.node}) {
		t.Fatalf("persisted claim: %+v, %v", saved, err)
	}
}

func checkTransaction(t *testing.T, config DatabaseConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), conformanceDeadline)
	defer cancel()
	var db *Store
	firstCompletion := make(chan error, 1)
	retryCompletion := make(chan struct{})
	finalCompletion := make(chan error, 1)
	worker := &conformanceWorker{run: func(ctx context.Context, job *river.Job[conformanceJob]) error {
		fence, err := db.Claim(ctx, "movie:1", job.JobRow)
		if err != nil {
			firstCompletion <- err
			return err
		}
		complete := func() error {
			return Complete(ctx, db, fence, job, func(tx *Tx) error {
				if err := tx.Catalog.Search.UpdateOneID("initial").SetState(search.StateSucceeded).Exec(ctx); err != nil {
					return err
				}
				if err := tx.Publish(ctx, "movies", "movie.updated", "initial"); err != nil {
					return err
				}
				_, err := db.Queue.InsertTx(ctx, tx.SQL, conformanceJob{Target: "next"}, &river.InsertOpts{ScheduledAt: time.Now().Add(time.Hour)})
				return err
			})
		}
		firstCompletion <- complete()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-retryCompletion:
		}
		err = complete()
		finalCompletion <- err
		return err
	}}
	db = openConformanceStoreConfig(t, ctx, t.TempDir(), worker, config)

	insert := func(tx *Tx) error {
		_, err := tx.Catalog.Item.Create().SetKind(item.KindMovie).SetTitle("Original").SetCleanTitle("original").SetSortKey(0).Save(ctx)
		if err != nil {
			return err
		}
		if err := tx.Catalog.Search.Create().SetID("initial").SetItemID(1).Exec(ctx); err != nil {
			return err
		}
		if err := tx.Publish(ctx, "movies", "movie.created", "initial"); err != nil {
			return err
		}
		_, err = db.Queue.InsertTx(ctx, tx.SQL, conformanceJob{Target: "initial"}, nil)
		return err
	}

	aborted := errors.New("rollback enqueue")
	err := db.Transact(ctx, func(tx *Tx) error {
		if err := insert(tx); err != nil {
			return err
		}
		return aborted
	})
	if !errors.Is(err, aborted) {
		t.Fatalf("enqueue rollback = %v", err)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{})

	if err := db.Transact(ctx, insert); err != nil {
		t.Fatal(err)
	}
	assertSearchState := func(want search.State) {
		t.Helper()
		row, err := db.Catalog.Search.Get(ctx, "initial")
		if err != nil || row.State != want {
			t.Fatalf("search after completion: %+v, %v (wanted state %q)", row, err, want)
		}
	}
	// Abort at the River update, after the domain write, event and enqueue
	// have all run. A transaction split would leave partial effects behind.
	inject := []string{`
		CREATE TRIGGER fail_completion BEFORE UPDATE OF state ON river_job
		WHEN NEW.state = 'completed'
		BEGIN SELECT RAISE(ABORT, 'conformance completion failure'); END`}
	drop := "DROP TRIGGER fail_completion"
	if db.IsPostgres() {
		inject = []string{`CREATE FUNCTION fail_completion() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'conformance completion failure'; END; $$`,
			`CREATE TRIGGER fail_completion BEFORE UPDATE OF state ON river_job
			 FOR EACH ROW WHEN (NEW.state = 'completed') EXECUTE FUNCTION fail_completion()`}
		drop += " ON river_job"
	}
	for _, stmt := range inject {
		if _, err := db.State.DB.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	startConformanceQueue(t, ctx, db)
	select {
	case err := <-firstCompletion:
		if err == nil || !strings.Contains(err.Error(), "conformance completion failure") {
			t.Fatalf("completion should fail at injected River update, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{movies: 1, searches: 1, events: 1, running: 1})
	assertSearchState(search.StateQueued)
	if _, err := db.State.DB.ExecContext(ctx, drop); err != nil {
		t.Fatal(err)
	}
	close(retryCompletion)
	select {
	case err := <-finalCompletion:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{movies: 1, searches: 1, events: 2, completed: 1, scheduled: 1})
	assertSearchState(search.StateSucceeded)
}

type conformanceRows struct {
	movies, searches, events, running, completed, scheduled, totalJobs int
}

func assertConformanceRows(t *testing.T, ctx context.Context, db *sql.DB, want conformanceRows) {
	t.Helper()
	const query = `SELECT
		(SELECT count(*) FROM items WHERE kind = 'movie'),
		(SELECT count(*) FROM searches),
		(SELECT count(*) FROM events),
		(SELECT count(*) FROM river_job WHERE state = 'running'),
		(SELECT count(*) FROM river_job WHERE state = 'completed'),
		(SELECT count(*) FROM river_job WHERE state = 'scheduled'),
		(SELECT count(*) FROM river_job)`
	var got conformanceRows
	if err := db.QueryRowContext(ctx, query).Scan(&got.movies, &got.searches, &got.events, &got.running, &got.completed, &got.scheduled, &got.totalJobs); err != nil {
		t.Fatal(err)
	}
	want.totalJobs = want.running + want.completed + want.scheduled
	if got != want {
		t.Fatalf("persisted rows %+v, want %+v", got, want)
	}
}

func checkPendingDedupe(t *testing.T, config DatabaseConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), conformanceDeadline)
	defer cancel()
	db := openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)
	followUp := conformanceJob{Target: "observe this download"}
	opts := &river.InsertOpts{
		ScheduledAt: time.Now().Add(time.Hour),
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByState: []rivertype.JobState{rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateRunning, rivertype.JobStateScheduled},
		},
	}
	aborted := errors.New("rollback unique enqueue")
	if err := db.Transact(ctx, func(tx *Tx) error {
		inserted, err := db.Queue.InsertTx(ctx, tx.SQL, followUp, opts)
		if err != nil {
			return err
		}
		if inserted.UniqueSkippedAsDuplicate {
			return errors.New("first unique insert was unexpectedly deduped")
		}
		return aborted
	}); !errors.Is(err, aborted) {
		t.Fatalf("unique insert rollback = %v", err)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{})
	var first, duplicate, unrelated *rivertype.JobInsertResult
	err := db.Transact(ctx, func(tx *Tx) error {
		var err error
		if first, err = db.Queue.InsertTx(ctx, tx.SQL, followUp, opts); err != nil {
			return err
		}
		if duplicate, err = db.Queue.InsertTx(ctx, tx.SQL, followUp, opts); err != nil {
			return err
		}
		unrelated, err = db.Queue.InsertTx(ctx, tx.SQL, conformanceJob{Target: "other download"}, opts)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.UniqueSkippedAsDuplicate ||
		!duplicate.UniqueSkippedAsDuplicate || duplicate.Job.ID != first.Job.ID ||
		unrelated.UniqueSkippedAsDuplicate || unrelated.Job.ID == first.Job.ID {
		t.Fatalf("pending dedupe: first=%+v duplicate=%+v unrelated=%+v", first, duplicate, unrelated)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{scheduled: 2})
}

func TestSQLiteConformanceSchemaVersions(t *testing.T) {
	ctx := t.Context()
	db := openConformanceStore(t, ctx, t.TempDir(), nil)
	embedded, err := SchemaVersions()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.State.DB.QueryContext(ctx, "SELECT version FROM bonnyread_atlas_revisions ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var applied []string
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			t.Fatal(err)
		}
		applied = append(applied, version)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(embedded) == 0 || !slices.Equal(embedded, applied) {
		t.Fatalf("embedded versions %v differ from applied versions %v", embedded, applied)
	}
}

func TestSQLiteConformanceBackupWhileRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	started := make(chan struct{})
	resume := make(chan struct{})
	var db *Store
	worker := &conformanceWorker{run: func(ctx context.Context, job *river.Job[conformanceJob]) error {
		fence, err := db.Claim(ctx, "movie:1", job.JobRow)
		if err != nil {
			return err
		}
		close(started)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-resume:
		}
		return Complete(ctx, db, fence, job, func(tx *Tx) error {
			return tx.Publish(ctx, "movies", "movie.completed", job.Args.Target)
		})
	}}
	stateDir := t.TempDir()
	db = openConformanceStore(t, ctx, stateDir, worker)
	if _, err := db.State.DB.ExecContext(ctx, "PRAGMA wal_autocheckpoint = 0"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Queue.Insert(ctx, conformanceJob{Target: "backup"}, nil); err != nil {
		t.Fatal(err)
	}
	startConformanceQueue(t, ctx, db)
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	schema, err := backup.CurrentSchemaVersion(ctx, db.State.DB)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "active.tar.zst")
	if err := backup.CreateManualPhysicalArchive(ctx, db.State.DB, archive, backup.Meta{
		AppVersion: "0.2.0", SchemaVersion: schema, Node: "conformance", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	var busy, frames, checkpointed int
	if err := db.State.DB.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&busy, &frames, &checkpointed); err != nil {
		t.Fatal(err)
	}
	if busy != 0 || frames <= 0 || frames != checkpointed {
		t.Fatalf("checkpoint while job was running: busy=%d frames=%d checkpointed=%d", busy, frames, checkpointed)
	}
	if err := db.State.DB.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &checkpointed); err != nil {
		t.Fatal(err)
	}
	if busy != 0 || frames != 0 || checkpointed != 0 {
		t.Fatalf("truncate while job was running: busy=%d frames=%d checkpointed=%d", busy, frames, checkpointed)
	}
	close(resume)
	if err := db.Queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{events: 1, completed: 1})

	extracted, err := backup.Extract(ctx, archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := backup.IntegrityCheck(ctx, extracted); err != nil {
		t.Fatal(err)
	}
	snapshot, err := sql.Open("sqlite", extracted)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	assertConformanceRows(t, ctx, snapshot, conformanceRows{running: 1})
	var generation int
	if err := snapshot.QueryRowContext(ctx, "SELECT generation FROM subjects WHERE id = 'movie:1'").Scan(&generation); err != nil || generation != 1 {
		t.Fatalf("snapshot subject generation = %d, %v", generation, err)
	}
}

func checkCancellationFence(t *testing.T, config DatabaseConfig) {
	ctx := t.Context()
	db := openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)
	if _, err := db.Queue.Insert(ctx, conformanceJob{Target: "cancelled"}, nil); err != nil {
		t.Fatal(err)
	}
	job := claimConformanceJob(t, ctx, db)
	fence, err := db.Claim(ctx, "movie:1", job.JobRow)
	if err != nil {
		t.Fatal(err)
	}
	// River durably records the cancellation request before its worker sees
	// the signal. A late worker can still have a live Go context at this point.
	requested, err := db.Queue.JobCancel(ctx, job.ID)
	if err != nil || requested.State != rivertype.JobStateRunning {
		t.Fatalf("cancel running job: %+v, %v", requested, err)
	}
	assertConformanceFence(t, ctx, db, fence, job)
	if _, err := db.Claim(ctx, "movie:1", job.JobRow); !errors.Is(err, ErrStaleClaim) {
		t.Fatalf("cancelled job could still take a subject fence: %v", err)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{running: 1})
}

func checkSubjectFence(t *testing.T, config DatabaseConfig) {
	ctx := t.Context()
	db := openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)
	if _, err := db.Queue.Insert(ctx, conformanceJob{Target: "first"}, nil); err != nil {
		t.Fatal(err)
	}
	first := claimConformanceJob(t, ctx, db)
	oldFence, err := db.Claim(ctx, "movie:1", first.JobRow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Queue.Insert(ctx, conformanceJob{Target: "replacement"}, nil); err != nil {
		t.Fatal(err)
	}
	// Bypass the production worker slot to isolate the generation guard.
	// The first queue row is still running with the original claim identity.
	peer := db
	if config.IsPostgres() {
		peer = openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)
	}
	replacement := claimConformanceJob(t, ctx, peer)
	// Cleanup and source release can both be running in River, on different
	// queues or nodes. Only one may claim an idle subject and do its work.
	type result struct {
		db    *Store
		job   *river.Job[conformanceJob]
		fence Fence
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, contender := range []result{{db: db, job: first}, {db: peer, job: replacement}} {
		go func() {
			<-start
			contender.fence, contender.err = contender.db.ClaimIdle(ctx, "cleanup:1", contender.job.JobRow)
			results <- contender
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, ErrSubjectBusy) {
		t.Fatalf("concurrent cleanup subject claims: winner %v, loser %v", winner.err, loser.err)
	}
	if err := winner.db.Transact(ctx, func(tx *Tx) error {
		return winner.db.CheckFence(ctx, tx, winner.fence, winner.job.JobRow)
	}); err != nil {
		t.Fatalf("running cleanup subject lost its fence: %v", err)
	}

	if err := db.Transact(ctx, func(tx *Tx) error { return db.CheckAttempt(ctx, tx, first.JobRow) }); err != nil {
		t.Fatal(err)
	}
	newFence, err := peer.Claim(ctx, oldFence.Subject, replacement.JobRow)
	if err != nil {
		t.Fatal(err)
	}
	if newFence.Generation != oldFence.Generation+1 {
		t.Fatalf("replacement fence %+v, previous %+v", newFence, oldFence)
	}
	assertConformanceFence(t, ctx, db, oldFence, first)
	if err := peer.Transact(ctx, func(tx *Tx) error { return peer.CheckFence(ctx, tx, newFence, replacement.JobRow) }); err != nil {
		t.Fatal(err)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{running: 2})
}

func assertConformanceFence(t *testing.T, ctx context.Context, db *Store, fence Fence, job *river.Job[conformanceJob]) {
	t.Helper()
	called := false
	err := Complete(ctx, db, fence, job, func(*Tx) error {
		called = true
		return errors.New("stale work was allowed to run")
	})
	if called || !errors.Is(err, ErrStaleClaim) {
		t.Fatalf("stale completion called work=%t, error=%v", called, err)
	}
}

func TestSQLiteConformanceWorkerTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), conformanceDeadline)
	defer cancel()
	var db *Store
	result := make(chan error, 1)
	worker := &conformanceWorker{timeout: time.Second, run: func(ctx context.Context, job *river.Job[conformanceJob]) error {
		fence, err := db.Claim(ctx, "movie:1", job.JobRow)
		if err != nil {
			result <- err
			return err
		}
		<-ctx.Done()
		err = Complete(ctx, db, fence, job, func(tx *Tx) error {
			return tx.Publish(ctx, "movies", "movie.late", job.ID)
		})
		result <- err
		return err
	}}
	db = openConformanceStore(t, ctx, t.TempDir(), worker)
	if _, err := db.Queue.Insert(ctx, conformanceJob{Target: "timeout"}, &river.InsertOpts{MaxAttempts: 1}); err != nil {
		t.Fatal(err)
	}
	startConformanceQueue(t, ctx, db)
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timed-out worker completion = %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := db.Queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if count, err := db.Catalog.Event.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("timed-out worker wrote %d events, err=%v", count, err)
	}
}

func TestSQLiteConformanceSubjectSerialization(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), conformanceDeadline)
	defer cancel()
	var db *Store
	claimed := make(chan Fence, 2)
	resume := make(chan struct{})
	worker := &conformanceWorker{run: func(ctx context.Context, job *river.Job[conformanceJob]) error {
		fence, err := db.Claim(ctx, "movie:1", job.JobRow)
		if err != nil {
			return err
		}
		claimed <- fence
		if job.Args.Target == "first" {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-resume:
			}
		}
		return Complete(ctx, db, fence, job, func(tx *Tx) error {
			return tx.Publish(ctx, "movies", "movie.completed", job.Args.Target)
		})
	}}
	db = openConformanceStore(t, ctx, t.TempDir(), worker)
	if _, err := db.Queue.Insert(ctx, conformanceJob{Target: "first"}, nil); err != nil {
		t.Fatal(err)
	}
	startConformanceQueue(t, ctx, db)

	waitForGeneration := func(want int64) {
		t.Helper()
		select {
		case fence := <-claimed:
			if fence.Generation != want {
				t.Fatalf("claim generation %d, want %d", fence.Generation, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	waitForGeneration(1)
	second, err := db.Queue.Insert(ctx, conformanceJob{Target: "second"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the first attempt in flight for at least one fetch poll.
	select {
	case fence := <-claimed:
		t.Fatalf("second attempt overlapped the first: %+v", fence)
	case <-time.After(time.Second):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	queued, err := db.Queue.JobGet(ctx, second.Job.ID)
	if err != nil || queued.State != rivertype.JobStateAvailable || queued.Attempt != 0 {
		t.Fatalf("second job while first is running: %+v, %v", queued, err)
	}
	close(resume)
	waitForGeneration(2)
	if err := db.Queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{events: 2, completed: 2})
}

func TestPlatformStoreConformance(t *testing.T) {
	for _, tc := range []struct {
		name  string
		check func(*testing.T, DatabaseConfig)
	}{
		{"competing_claims", checkCompetingClaims},
		{"transaction", checkTransaction},
		{"pending_dedupe", checkPendingDedupe},
		{"cancellation_fence", checkCancellationFence},
		{"subject_fence", checkSubjectFence},
		{"shutdown_fence", checkShutdownFence},
		{"periodic_schedule", checkPeriodicSchedule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("sqlite", func(t *testing.T) { tc.check(t, DatabaseConfig{}) })
			t.Run("postgres", func(t *testing.T) { tc.check(t, PostgreSQL(storetest.PostgresDSN(t))) })
		})
	}
}

type conformanceSchedule struct{ first atomic.Bool }

func (schedule *conformanceSchedule) Next(now time.Time) time.Time {
	if schedule.first.CompareAndSwap(false, true) {
		return now.Add(time.Second)
	}
	return now.Add(time.Hour)
}

func checkPeriodicSchedule(t *testing.T, config DatabaseConfig) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	ran := make(chan int64, 8)
	worker := &conformanceWorker{run: func(_ context.Context, job *river.Job[conformanceJob]) error {
		ran <- job.ID
		return nil
	}}
	one := openConformanceStoreConfig(t, ctx, t.TempDir(), worker, config)
	stores := []*Store{one}
	if config.IsPostgres() {
		two := openConformanceStoreConfig(t, ctx, t.TempDir(), worker, config)
		stores = append(stores, two)
	}
	for _, db := range stores {
		db.Queue.PeriodicJobs().Add(river.NewPeriodicJob(&conformanceSchedule{}, func() (river.JobArgs, *river.InsertOpts) {
			return conformanceJob{Target: "scheduled"}, nil
		}, &river.PeriodicJobOpts{ID: "conformance.once"}))
		startConformanceQueue(t, ctx, db)
	}
	select {
	case id := <-ran:
		for {
			job, err := one.Queue.JobGet(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if job.State == rivertype.JobStateCompleted {
				if job.Attempt != 1 {
					t.Fatalf("periodic job took %d attempts", job.Attempt)
				}
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(25 * time.Millisecond):
			}
		}
	case <-ctx.Done():
		t.Fatal("the periodic job did not run")
	}
	select {
	case id := <-ran:
		t.Fatalf("duplicate scheduled execution: job %d", id)
	case <-time.After(600 * time.Millisecond):
	}
	jobs, err := one.Queue.JobList(ctx, river.NewJobListParams().Kinds(conformanceJob{}.Kind()))
	if err != nil || len(jobs.Jobs) != 1 {
		t.Fatalf("periodic jobs = %v, %v", jobs, err)
	}
}
