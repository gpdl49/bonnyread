package housekeeping

import (
	"context"
	"fmt"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/metrics"
	"github.com/gpdl49/bonnyread/internal/store"
)

const (
	parentKind = "housekeeping.run"
	taskKind   = "housekeeping.task"
)

type parentArgs struct{}

func (parentArgs) Kind() string { return parentKind }

type taskArgs struct {
	Name string `json:"name"`
}

func (taskArgs) Kind() string { return taskKind }

// Service wires the housekeeping registry to River.
type Service struct {
	store    *store.Store
	registry *Registry
	now      func() time.Time
}

// NewService returns a housekeeping runner.
func NewService(db *store.Store, reg *Registry) *Service {
	return &Service{store: db, registry: reg, now: time.Now}
}

type parentWorker struct {
	river.WorkerDefaults[parentArgs]
	service *Service
}

func (w *parentWorker) Work(ctx context.Context, job *river.Job[parentArgs]) error {
	tasks := w.service.registry.Tasks()
	if len(tasks) == 0 {
		return nil
	}
	params := make([]river.InsertManyParams, 0, len(tasks))
	for _, task := range tasks {
		params = append(params, river.InsertManyParams{
			Args: taskArgs{Name: task.Name},
			InsertOpts: &river.InsertOpts{
				Priority:    4, // background (PLT-031)
				MaxAttempts: 1,
				Metadata:    parentMetadata(job.ID),
				UniqueOpts: river.UniqueOpts{
					ByArgs:   true,
					ByPeriod: 23 * time.Hour,
					ByState: []rivertype.JobState{
						rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
						rivertype.JobStateScheduled, rivertype.JobStateRetryable,
					},
				},
			},
		})
	}
	_, err := w.service.store.Queue.InsertMany(ctx, params)
	return err
}

func parentMetadata(parentID int64) []byte {
	return fmt.Appendf(nil, `{"housekeeping_parent_id":%d}`, parentID)
}

type taskWorker struct {
	river.WorkerDefaults[taskArgs]
	service *Service
}

func (w *taskWorker) Timeout(job *river.Job[taskArgs]) time.Duration {
	if task, ok := w.service.registry.Lookup(job.Args.Name); ok {
		return task.Timeout
	}
	return 5 * time.Minute
}

func (w *taskWorker) Work(ctx context.Context, job *river.Job[taskArgs]) error {
	task, ok := w.service.registry.Lookup(job.Args.Name)
	if !ok {
		metrics.ObserveHousekeeping(job.Args.Name, "unknown", 0)
		return fmt.Errorf("unknown housekeeper %q", job.Args.Name)
	}
	result, err := task.Run(ctx)
	if err != nil {
		metrics.ObserveHousekeeping(task.Name, "error", 0)
		return err
	}
	metrics.ObserveHousekeeping(task.Name, "ok", result.Deleted)
	return nil
}

// RegisterWorkers adds housekeeping workers to River.
func (service *Service) RegisterWorkers(workers *river.Workers) {
	river.AddWorker(workers, &parentWorker{service: service})
	river.AddWorker(workers, &taskWorker{service: service})
}

func dailyUnique() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByPeriod: 23 * time.Hour, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateScheduled, rivertype.JobStateRetryable,
	}}
}

// dailyAt schedules once per day at a fixed UTC time.
type dailyAt struct{ hour, minute int }

func (d dailyAt) Next(current time.Time) time.Time {
	current = current.UTC()
	next := time.Date(current.Year(), current.Month(), current.Day(), d.hour, d.minute, 0, 0, time.UTC)
	if !next.After(current) {
		next = next.AddDate(0, 0, 1)
	}
	return next
}

// PeriodicJob returns the daily housekeeping parent schedule (PLT-107).
func (service *Service) PeriodicJob() *river.PeriodicJob {
	return river.NewPeriodicJob(dailyAt{hour: 4, minute: 15}, func() (river.JobArgs, *river.InsertOpts) {
		return parentArgs{}, &river.InsertOpts{Priority: 4, UniqueOpts: dailyUnique()}
	}, &river.PeriodicJobOpts{ID: parentKind, RunOnStart: false})
}

// EnqueueParent inserts a housekeeping parent job immediately (tests).
func (service *Service) EnqueueParent(ctx context.Context) error {
	_, err := service.store.Queue.Insert(ctx, parentArgs{}, &river.InsertOpts{
		Priority: 4, UniqueOpts: dailyUnique(),
	})
	return err
}
