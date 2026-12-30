package app

import (
	"context"
	"fmt"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestPlatformWorkflowFollowUpDedupe(t *testing.T) {
	cases := []struct {
		action string
		state  rivertype.JobState
		legacy bool
	}{
		{action: "observe", state: rivertype.JobStateAvailable},
		{action: "observe", state: rivertype.JobStateScheduled},
		{action: "observe", state: rivertype.JobStateRetryable},
		{action: "reindex", state: rivertype.JobStateRunning},
		{action: "observe", state: rivertype.JobStateScheduled, legacy: true},
		{action: workflow.TVSubmitAction, state: rivertype.JobStateScheduled},
		{action: workflow.TVObserveAction, state: rivertype.JobStateRetryable},
		{action: workflow.TVImportAction, state: rivertype.JobStateRunning},
	}
	for _, tc := range cases {
		name := tc.action + "/" + string(tc.state)
		if tc.legacy {
			name += "/legacy"
		}
		t.Run(name, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
				ctx := t.Context()
				db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				app := &App{store: db}
				workers := river.NewWorkers()
				river.AddWorker(workers, &worker{app: app})
				if err := db.ConfigureQueue(workers); err != nil {
					t.Fatal(err)
				}
				args := workflow.Args{Action: tc.action, ItemID: 1, Target: "same-target", Owner: "owner"}
				enqueue := func() int64 {
					t.Helper()
					var id int64
					if err := db.Transact(ctx, func(tx *store.Tx) error {
						job, err := app.enqueue(ctx, tx, args, workflow.ObservationDelay)
						if err == nil {
							id = job.ID
						}
						return err
					}); err != nil {
						t.Fatal(err)
					}
					return id
				}

				wantEvents := 1
				var first int64
				if tc.legacy {
					job, err := db.Queue.Insert(ctx, args, &river.InsertOpts{ScheduledAt: time.Now().Add(time.Hour)})
					if err != nil {
						t.Fatal(err)
					}
					first = job.Job.ID
					wantEvents = 0 // The direct insert bypassed event publishing.
				} else {
					first = enqueue()
				}
				if _, err := db.State.DB.ExecContext(ctx, store.Bind(config.IsPostgres(), "UPDATE river_job SET state = ? WHERE id = ?"), tc.state, first); err != nil {
					t.Fatal(err)
				}
				if duplicate := enqueue(); duplicate != first {
					t.Errorf("duplicate follow-up received job ID %d, want %d", duplicate, first)
				}
				count, err := db.Catalog.Event.Query().Where(event.TopicEQ("jobs")).Count(ctx)
				if err != nil || count != wantEvents {
					t.Errorf("duplicate follow-up left %d queued events, want %d (err=%v)", count, wantEvents, err)
				}
			})
		})
	}
}

type followUpConformanceWorker struct {
	river.WorkerDefaults[workflow.Args]
	app       *App
	completed chan error
}

func (worker *followUpConformanceWorker) Work(ctx context.Context, job *river.Job[workflow.Args]) error {
	err := worker.run(ctx, job)
	worker.completed <- err
	return err
}

func (worker *followUpConformanceWorker) run(ctx context.Context, job *river.Job[workflow.Args]) error {
	claim, err := worker.app.store.Claim(ctx, "movie:1", job.JobRow)
	if err != nil {
		return err
	}
	work := attempt{app: worker.app, job: job, fence: claim}
	return work.complete(ctx, func(tx *store.Tx) error {
		if claim.Generation == 3 {
			return nil
		}
		first, err := worker.app.enqueue(ctx, tx, job.Args, 0)
		if err != nil {
			return err
		}
		if first.ID == job.ID {
			return fmt.Errorf("running job %d deduped its own successor", job.ID)
		}
		second, err := worker.app.enqueue(ctx, tx, job.Args, 0)
		if err != nil {
			return err
		}
		if second.ID != first.ID {
			return fmt.Errorf("two successors of job %d received IDs %d and %d", job.ID, first.ID, second.ID)
		}
		return nil
	})
}

func TestPlatformWorkflowSelfRescheduling(t *testing.T) {
	for _, action := range []string{"submit", "observe", workflow.TVSubmitAction, workflow.TVObserveAction} {
		t.Run(action, func(t *testing.T) {
			checkPlatformEngines(t, func(t *testing.T, config store.DatabaseConfig) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				app := &App{store: db}
				worker := &followUpConformanceWorker{app: app, completed: make(chan error, 3)}
				workers := river.NewWorkers()
				river.AddWorker(workers, worker)
				if err := db.ConfigureQueue(workers, workflow.TVQueue); err != nil {
					t.Fatal(err)
				}
				if err := db.Transact(ctx, func(tx *store.Tx) error {
					_, err := app.enqueue(ctx, tx, workflow.Args{Action: action, ItemID: 1, Target: "download", Owner: "owner"}, 0)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if err := app.Start(ctx); err != nil {
					t.Fatal(err)
				}
				defer func() {
					stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if err := app.Stop(stopCtx); err != nil {
						t.Error(err)
					}
				}()
				for range 3 {
					select {
					case err := <-worker.completed:
						if err != nil {
							t.Fatal(err)
						}
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
				if err := db.Queue.Stop(ctx); err != nil {
					t.Fatal(err)
				}
				jobs, err := db.Queue.JobList(ctx, river.NewJobListParams())
				if err != nil {
					t.Fatal(err)
				}
				if len(jobs.Jobs) != 3 {
					t.Fatalf("saved %d jobs, want one per chain link", len(jobs.Jobs))
				}
				for _, job := range jobs.Jobs {
					if job.State != rivertype.JobStateCompleted || job.Attempt != 1 {
						t.Fatalf("chain job %d ended in %s attempt %d", job.ID, job.State, job.Attempt)
					}
				}
				events, err := db.Catalog.Event.Query().Where(event.TopicEQ("jobs")).All(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if len(events) != 6 {
					t.Fatalf("saved %d job events, want one enqueue and completion per link", len(events))
				}
			})
		})
	}
}

func checkPlatformEngines(t *testing.T, check func(*testing.T, store.DatabaseConfig)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { check(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { check(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}
