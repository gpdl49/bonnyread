package health

import (
	"context"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store"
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
	NodeID  string `json:"nodeId,omitempty"`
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
	service func() *Service
}

func (worker *runWorker) Work(ctx context.Context, job *river.Job[RunArgs]) error {
	return worker.service().RunCheck(ctx, job.Args.CheckID)
}

type pruneWorker struct {
	river.WorkerDefaults[PruneArgs]
	service func() *Service
}

func (worker *pruneWorker) Work(ctx context.Context, _ *river.Job[PruneArgs]) error {
	service := worker.service()
	_, err := PruneResolved(ctx, service.store.Catalog, service.now())
	return err
}

// RunWorker and PruneWorker resolve the service after composition has
// finished binding the registered checks.
func RunWorker(service func() *Service) river.Worker[RunArgs] {
	return &runWorker{service: service}
}

func PruneWorker(service func() *Service) river.Worker[PruneArgs] {
	return &pruneWorker{service: service}
}

// RegisterWorkers adds the health job workers.
func (service *Service) RegisterWorkers(workers *river.Workers) {
	getService := func() *Service { return service }
	river.AddWorker(workers, RunWorker(getService))
	river.AddWorker(workers, PruneWorker(getService))
}

// CheckSchedule is one check's periodic run.
type CheckSchedule struct {
	CheckID  string
	Interval time.Duration
}

// Schedules returns one schedule per check at its interval; the platform
// scheduler runs them (PLT-046). Resolved-issue retention runs through the
// housekeeping framework (PLT-108).
func (service *Service) Schedules() []CheckSchedule {
	schedules := make([]CheckSchedule, 0, len(service.ids))
	for _, id := range service.ids {
		schedules = append(schedules, CheckSchedule{CheckID: id, Interval: service.checks[id].Interval()})
	}
	return schedules
}

// RunUnique dedupes a check's run against other pending or running runs.
func RunUnique() river.UniqueOpts { return runUnique() }

// EnqueueTriggered schedules health.run for a check at now + TriggerDelay.
// A pending or running job for the same check absorbs the request.
func EnqueueTriggered(ctx context.Context, db *store.Store, checkID string, now time.Time) error {
	_, err := db.Queue.Insert(ctx, RunArgs{CheckID: checkID}, &river.InsertOpts{
		ScheduledAt: now.UTC().Add(TriggerDelay),
		UniqueOpts:  runUnique(),
	})
	return err
}
