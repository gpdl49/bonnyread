package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivertype"
)

const conformanceCrashDir = "BONNYREAD_CONFORMANCE_CRASH_DIR"

func TestSQLiteConformanceHardRestart(t *testing.T) {
	if dir := os.Getenv(conformanceCrashDir); dir != "" {
		runConformanceCrash(t, dir)
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	dir := t.TempDir()
	jobID := seedConformanceCrashJob(t, ctx, dir)
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	command.Env = append(os.Environ(), conformanceCrashDir+"="+dir)
	output, err := command.CombinedOutput()
	var exited *exec.ExitError
	if ctx.Err() != nil || !errors.As(err, &exited) || exited.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("worker subprocess result: %v (%s)", err, output)
	}

	var db *Store
	var staleJob *river.Job[conformanceJob]
	var staleFence Fence
	replayed := make(chan error, 1)
	worker := &conformanceWorker{
		retryAt: time.Now(),
		run: func(ctx context.Context, job *river.Job[conformanceJob]) error {
			err := replayConformanceJob(ctx, db, job, staleJob, staleFence)
			replayed <- err
			return err
		},
	}
	// Opening the same directory proves that SIGKILL also released the flock.
	db = openConformanceStore(t, ctx, dir, worker)
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{running: 1})
	old, err := db.Queue.JobGet(ctx, jobID)
	if err != nil || old.Attempt != 1 || old.State != rivertype.JobStateRunning {
		t.Fatalf("first attempt after crash: %+v, %v", old, err)
	}
	subject, err := db.Catalog.Subject.Get(ctx, "movie:1")
	if err != nil || subject.JobID != jobID || subject.Generation != 1 || subject.Attempt != 1 {
		t.Fatalf("claim after crash: %+v, %v", subject, err)
	}
	staleFence = Fence{Subject: subject.ID, Generation: subject.Generation}

	// Age only the running timestamp to cross the real rescuer horizon in a
	// fast test. River still decides when to retry and performs both transitions.
	old, err = riversqlite.New(db.State.DB).GetExecutor().JobUpdateFull(ctx, &riverdriver.JobUpdateFullParams{
		ID:                  jobID,
		AttemptedAtDoUpdate: true,
		AttemptedAt:         new(time.Now().Add(-time.Hour)),
	})
	if err != nil {
		t.Fatal(err)
	}
	staleJob = &river.Job[conformanceJob]{JobRow: old}
	startConformanceQueue(t, ctx, db)
	select {
	case err := <-replayed:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := db.Queue.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	assertConformanceRows(t, ctx, db.State.DB, conformanceRows{movies: 1, events: 1, completed: 1})
	final, err := db.Queue.JobGet(ctx, jobID)
	if err != nil || final.Attempt != 2 || final.State != rivertype.JobStateCompleted {
		t.Fatalf("replayed job: %+v, %v", final, err)
	}
}

func seedConformanceCrashJob(t *testing.T, ctx context.Context, dir string) int64 {
	t.Helper()
	db, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	workers := river.NewWorkers()
	river.AddWorker(workers, &conformanceWorker{})
	if err := db.ConfigureQueue(workers, nil); err != nil {
		t.Fatal(err)
	}
	job, err := db.Queue.Insert(ctx, conformanceJob{Target: "restart"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return job.Job.ID
}

func runConformanceCrash(t *testing.T, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var db *Store
	failed := make(chan error, 1)
	worker := &conformanceWorker{run: func(ctx context.Context, job *river.Job[conformanceJob]) error {
		fence, err := db.Claim(ctx, "movie:1", job.JobRow)
		if err == nil {
			err = Complete(ctx, db, fence, job, func(tx *Tx) error {
				if err := writeConformanceReplay(ctx, tx, job.Args.Target); err != nil {
					return err
				}
				return syscall.Kill(os.Getpid(), syscall.SIGKILL)
			})
		}
		failed <- err
		return err
	}}
	db = openConformanceStore(t, ctx, dir, worker)
	startConformanceQueue(t, ctx, db)
	select {
	case err := <-failed:
		t.Fatalf("worker returned before SIGKILL: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func replayConformanceJob(ctx context.Context, db *Store, job, staleJob *river.Job[conformanceJob], staleFence Fence) error {
	if job.ID != staleJob.ID || job.Attempt != staleJob.Attempt+1 {
		return fmt.Errorf("unexpected rescued job %d attempt %d", job.ID, job.Attempt)
	}
	// The old subject row still matches. The River attempt check must fence
	// the stale worker even before the replacement claims the subject.
	if err := Complete(ctx, db, staleFence, staleJob, func(tx *Tx) error {
		return writeConformanceReplay(ctx, tx, "stale")
	}); !errors.Is(err, ErrStaleClaim) {
		return fmt.Errorf("stale completion after River reclaimed the job: %v", err)
	}
	fence, err := db.Claim(ctx, staleFence.Subject, job.JobRow)
	if err != nil {
		return err
	}
	if fence.Generation != staleFence.Generation+1 {
		return fmt.Errorf("rescued subject generation %d, previous %d", fence.Generation, staleFence.Generation)
	}
	return Complete(ctx, db, fence, job, func(tx *Tx) error {
		return writeConformanceReplay(ctx, tx, job.Args.Target)
	})
}

func writeConformanceReplay(ctx context.Context, tx *Tx, target string) error {
	if err := tx.Catalog.Movie.Create().SetMetadataID(target).SetTitle("Restart fixture").SetYear(2026).SetSlot("test").Exec(ctx); err != nil {
		return err
	}
	return tx.Publish(ctx, "movies", "movie.created", target)
}
