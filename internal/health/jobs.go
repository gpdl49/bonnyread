package health

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/store"
)

const (
	RunKind   = "health.run"
	PruneKind = "health.prune"
	// TriggerDelay debounces triggered runs (PLT-093).
	TriggerDelay = 5 * time.Second
)

// RunArgs runs one check. Jobs with the same check are deduplicated while
// one is pending or running, so bursts of trigger events collapse into one
// run. River requires running in the unique state set, so an event that
// arrives during a run is covered by that run or the next scheduled one.
type RunArgs struct {
	CheckID string `json:"checkId"`
}

func (RunArgs) Kind() string { return RunKind }

type PruneArgs struct{}

func (PruneArgs) Kind() string { return PruneKind }

func runUnique() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable,
		rivertype.JobStateRunning, rivertype.JobStateScheduled,
	}}
}

type runWorker struct {
	river.WorkerDefaults[RunArgs]
	service *Service
}

func (worker *runWorker) Work(ctx context.Context, job *river.Job[RunArgs]) error {
	return worker.service.RunCheck(ctx, job.Args.CheckID)
}

type pruneWorker struct {
	river.WorkerDefaults[PruneArgs]
	service *Service
}

func (worker *pruneWorker) Work(ctx context.Context, _ *river.Job[PruneArgs]) error {
	_, err := PruneResolved(ctx, worker.service.store.Catalog, worker.service.now())
	return err
}

// RegisterWorkers adds the health job workers.
func (service *Service) RegisterWorkers(workers *river.Workers) {
	river.AddWorker(workers, &runWorker{service: service})
	river.AddWorker(workers, &pruneWorker{service: service})
}

// PeriodicJobs returns one schedule per check at its interval, run on start,
// and a daily prune of resolved issues (PLT-108).
func (service *Service) PeriodicJobs() []*river.PeriodicJob {
	jobs := make([]*river.PeriodicJob, 0, len(service.ids)+1)
	for _, id := range service.ids {
		check := service.checks[id]
		jobs = append(jobs, river.NewPeriodicJob(
			river.PeriodicInterval(check.Interval()),
			func() (river.JobArgs, *river.InsertOpts) {
				return RunArgs{CheckID: id}, &river.InsertOpts{UniqueOpts: runUnique()}
			},
			&river.PeriodicJobOpts{ID: RunKind + ":" + id, RunOnStart: true},
		))
	}
	jobs = append(jobs, river.NewPeriodicJob(
		river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) {
			return PruneArgs{}, &river.InsertOpts{UniqueOpts: runUnique()}
		},
		&river.PeriodicJobOpts{ID: PruneKind, RunOnStart: true},
	))
	return jobs
}

// EnqueueTriggered schedules health.run for a check at now + TriggerDelay.
// A pending or running job for the same check absorbs the request.
func EnqueueTriggered(ctx context.Context, db *store.Store, checkID string, now time.Time) error {
	_, err := db.Queue.Insert(ctx, RunArgs{CheckID: checkID}, &river.InsertOpts{
		ScheduledAt: now.UTC().Add(TriggerDelay),
		UniqueOpts:  runUnique(),
	})
	return err
}
