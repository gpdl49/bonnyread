package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

type exampleJob struct{}

func (exampleJob) Kind() string { return "fixture_test" }

type exampleWorker struct {
	river.WorkerDefaults[exampleJob]
	store *Store
	out   chan error
}

func (worker *exampleWorker) Work(ctx context.Context, job *river.Job[exampleJob]) error {
	claim, err := worker.store.Claim(ctx, "fixture", job.JobRow)
	if err != nil {
		worker.out <- err
		return err
	}
	err = Complete(ctx, worker.store, claim, job, func(tx *Tx) error {
		return tx.Publish(ctx, "jobs", "job", map[string]any{"state": "succeeded"})
	})
	worker.out <- err
	return err
}

func TestMigrationsAndAtomicWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	workers := river.NewWorkers()
	worker := &exampleWorker{store: store, out: make(chan error, 1)}
	river.AddWorker(workers, worker)
	if err := store.ConfigureQueue(workers, nil); err != nil {
		t.Fatal(err)
	}

	aborted := errors.New("abort")
	if err := store.Transact(ctx, func(tx *Tx) error {
		if err := tx.Publish(ctx, "jobs", "job", map[string]any{"state": "queued"}); err != nil {
			return err
		}
		if _, err := store.Queue.InsertTx(ctx, tx.SQL, exampleJob{}, nil); err != nil {
			return err
		}
		return aborted
	}); !errors.Is(err, aborted) {
		t.Fatalf("rollback = %v", err)
	}
	var count int
	if err := store.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM river_job").Scan(&count); err != nil || count != 0 {
		t.Fatalf("queue rows after rollback = %d, %v", count, err)
	}
	var jobID int64
	if err := store.Transact(ctx, func(tx *Tx) error {
		result, err := store.Queue.InsertTx(ctx, tx.SQL, exampleJob{}, nil)
		if err != nil {
			return err
		}
		jobID = result.Job.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Queue.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = store.Queue.StopAndCancel(stop)
	}()
	select {
	case err := <-worker.out:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := store.Queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	job, err := store.Queue.JobGet(ctx, jobID)
	if err != nil || job.State != rivertype.JobStateCompleted {
		t.Fatalf("job after transaction = %+v, %v", job, err)
	}
	if err := store.Transact(ctx, func(tx *Tx) error {
		return store.CheckAttempt(ctx, tx, job)
	}); !errors.Is(err, ErrStaleClaim) {
		t.Fatalf("completed attempt remained eligible: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	restored, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	if count, err := restored.Catalog.Event.Query().Count(ctx); err != nil || count != 1 {
		t.Fatalf("event count after restart = %d, %v", count, err)
	}
}

func TestMigrationRefusesUnknownRevision(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Transact(ctx, func(tx *Tx) error {
		_, err := tx.SQL.ExecContext(ctx, "UPDATE bonnyread_atlas_revisions SET revision = X'ff'")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	failed, err := Open(ctx, dir)
	if err == nil {
		failed.Close()
		t.Fatal("corrupt revision did not close the migration gate")
	}
	if errors.Is(err, sql.ErrConnDone) {
		t.Fatal(err)
	}
}
