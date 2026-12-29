package housekeeping

import (
	"context"
	"fmt"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const (
	// ParentKind is the daily housekeeping parent job. The platform
	// scheduler enqueues it from the system schedule (PLT-046, PLT-107).
	ParentKind = "housekeeping.run"
	parentKind = ParentKind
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

func (service *Service) ParentWorker() river.Worker[parentArgs] {
	return &parentWorker{service: service}
}

func (service *Service) TaskWorker() river.Worker[taskArgs] {
	return &taskWorker{service: service}
}

// RegisterWorkers adds housekeeping workers to River.
func (service *Service) RegisterWorkers(workers *river.Workers) {
	river.AddWorker(workers, service.ParentWorker())
	river.AddWorker(workers, service.TaskWorker())
}

func dailyUnique() river.UniqueOpts {
	return river.UniqueOpts{ByArgs: true, ByPeriod: 23 * time.Hour, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
		rivertype.JobStateScheduled, rivertype.JobStateRetryable,
	}}
}

// EnqueueParent inserts a housekeeping parent job immediately (tests).
func (service *Service) EnqueueParent(ctx context.Context) error {
	_, err := service.store.Queue.Insert(ctx, parentArgs{}, &river.InsertOpts{
		Priority: 4, UniqueOpts: dailyUnique(),
	})
	return err
}
