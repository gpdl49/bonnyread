package health

import (
	"context"
	"database/sql"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/store/ent"
)

const (
	RunKind   = "health.run"
	pruneKind = "health.prune"
)

type RunArgs struct {
	CheckID string `json:"checkId"`
}

func (RunArgs) Kind() string { return RunKind }

type PruneArgs struct{}

func (PruneArgs) Kind() string { return pruneKind }

type runWorker struct {
	river.WorkerDefaults[RunArgs]
	runner *Runner
}

func (worker *runWorker) Work(ctx context.Context, job *river.Job[RunArgs]) error {
	return worker.runner.RunCheck(ctx, job.Args.CheckID)
}

type pruneWorker struct {
	river.WorkerDefaults[PruneArgs]
	catalog *ent.Client
	now     func() time.Time
}

func (worker *pruneWorker) Work(ctx context.Context, _ *river.Job[PruneArgs]) error {
	now := time.Now
	if worker.now != nil {
		now = worker.now
	}
	_, err := PruneResolved(ctx, worker.catalog, now())
	return err
}

// RegisterWorkers installs health River workers.
func RegisterWorkers(workers *river.Workers, runner *Runner, catalog *ent.Client) {
	river.AddWorker(workers, &runWorker{runner: runner})
	river.AddWorker(workers, &pruneWorker{catalog: catalog})
}

// EnqueueTriggered schedules a debounced health.run job (PLT-093).
func EnqueueTriggered(ctx context.Context, queue *river.Client[*sql.Tx], checkID string) error {
	pending := []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled,
	}
	active := append(pending, rivertype.JobStateRunning)
	_, err := queue.Insert(ctx, RunArgs{CheckID: checkID}, &river.InsertOpts{
		ScheduledAt: time.Now().UTC().Add(5 * time.Second),
		MaxAttempts: 3,
		UniqueOpts: river.UniqueOpts{
			ByArgs:  true,
			ByState: active,
		},
	})
	return err
}