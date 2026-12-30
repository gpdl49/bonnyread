package request

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/registry"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

const (
	FulfilVersion         = 1
	requestFulfilMinDelay = time.Minute
	requestFulfilMaxDelay = 15 * time.Minute
)

// requestFulfilOutput is the job's River output: why its last run did not
// fulfil the request. River stores it together with the outcome of the run.
type requestFulfilOutput struct {
	Reason model.RequestFulfilmentReason `json:"reason"`
	// Notified means that the job has published that it is blocked. Later runs
	// keep it, so that a job which stays or gets blocked again does not repeat it.
	Notified bool `json:"notified,omitempty"`
}

// requestFulfilMetadata retains the retry actor for older job readers.
type requestFulfilMetadata struct {
	Output     requestFulfilOutput `json:"output"` // rivertype.MetadataKeyOutput
	RetriedBy  string              `json:"retriedBy,omitempty"`
	Creator    string              `json:"job_creator"`
	Permission string              `json:"job_permission"`
}

// FulfilArgs identifies an approved request (DOM-068). Everything else is
// read from the request, so the arguments are also its uniqueness key.
type FulfilArgs struct {
	Version   int   `json:"version"`
	RequestID int64 `json:"requestId,string"`
}

func (FulfilArgs) Kind() string { return "request_fulfil" }

// InsertOpts allows one unfinished job per request. Waiting is a snooze, which
// uses no attempt; the attempts are for unexpected errors and interrupted runs.
func (FulfilArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 25, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled, rivertype.JobStateRunning,
	}}}
}

// queueFulfilment reports false if the request already has a job that
// has not finished. River's unique key decides that.
func (app *Service) queueFulfilment(ctx context.Context, tx *store.Tx, id int64, reason model.RequestFulfilmentReason, creator, permission, retriedBy string) (bool, error) {
	raw, err := json.Marshal(requestFulfilMetadata{Output: requestFulfilOutput{Reason: reason}, RetriedBy: retriedBy, Creator: creator, Permission: permission})
	if err != nil {
		return false, err
	}
	inserted, err := app.store.Queue.InsertTx(ctx, tx.SQL, FulfilArgs{Version: FulfilVersion, RequestID: id},
		&river.InsertOpts{ScheduledAt: time.Now().UTC().Add(requestFulfilMinDelay), Metadata: raw})
	if err != nil {
		return false, err
	}
	return !inserted.UniqueSkippedAsDuplicate, nil
}

// errFulfilmentMoot means that a job has nothing left to do, or can never do it.
var errFulfilmentMoot = errors.New("the request is not waiting to be fulfilled")

func waitingRequest(ctx context.Context, c *ent.Client, id int64) (*ent.Intent, error) {
	row, err := RecordQuery(c).Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved),
		intent.FulfilledAtIsNil(), intent.FulfilmentRootIDNotNil()).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, errFulfilmentMoot
	}
	return row, err
}

type FulfilWorker struct {
	river.WorkerDefaults[FulfilArgs]
	service *Service
}

func (*FulfilWorker) Timeout(*river.Job[FulfilArgs]) time.Duration {
	return 30 * time.Second
}

// Work fulfils an approved request in the root that its approver was authorized
// for. The effects, the stamp and the job's completion commit together. While
// anything refuses the request, the job waits without effects and tries again,
// because DOM-067 has no failed state. A withdrawal ends it.
func (w *FulfilWorker) Work(ctx context.Context, job *river.Job[FulfilArgs]) error {
	if job.Args.Version != FulfilVersion {
		return river.JobCancel(errors.New("unknown request fulfilment version"))
	}
	db := w.service.store
	row, err := waitingRequest(ctx, db.Catalog, job.Args.RequestID)
	if err == nil {
		err = w.fulfil(ctx, job, *row.FulfilmentRootID)
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, errFulfilmentMoot) {
		return river.JobCancel(err)
	}
	reason, known := model.FulfilmentReason(err)
	output := requestFulfilOutput{Reason: reason, Notified: FulfilmentNotified(job.JobRow)}
	if FulfilmentState(reason) == RequestFulfilmentBlocked && !output.Notified {
		notifyErr := w.service.NotifyBlockedFulfilment(ctx, job.JobRow, job.Args.RequestID, reason)
		if errors.Is(notifyErr, errFulfilmentMoot) {
			return river.JobCancel(notifyErr)
		}
		if notifyErr != nil {
			return errors.Join(err, notifyErr)
		}
		output.Notified = true
	}
	if outputErr := river.RecordOutput(ctx, output); outputErr != nil {
		return errors.Join(err, outputErr)
	}
	if !known {
		return err
	}
	delay := requestFulfilDelay(row, time.Now())
	slog.InfoContext(ctx, "Approved request is waiting to be fulfilled", "request", row.ID, "reason", reason, "retry_in", delay)
	return river.JobSnooze(delay)
}

func (w *FulfilWorker) fulfil(ctx context.Context, job *river.Job[FulfilArgs], root string) error {
	db := w.service.store
	// Check the root before the write transaction, which a mount that does not
	// respond would otherwise hold open on every attempt.
	folder, err := db.Catalog.RootFolder.Get(ctx, root)
	if ent.IsNotFound(err) {
		return model.BlockFulfilment(model.RequestFulfilmentReasonPlacementChanged, "The library root no longer exists.")
	}
	if err != nil {
		return err
	}
	if issue := w.service.inspectRoot(folder); issue != "" {
		return model.DeferFulfilment(model.RequestFulfilmentReasonStorageUnavailable, "The library root is unavailable.")
	}
	fence, err := db.Claim(ctx, "request:"+strconv.FormatInt(job.Args.RequestID, 10), job.JobRow)
	if err != nil {
		return err
	}
	return store.Complete(ctx, db, fence, job, func(tx *store.Tx) error {
		row, err := waitingRequest(ctx, tx.Catalog, job.Args.RequestID)
		if err != nil {
			return err
		}
		if err := w.service.kindForIntent(row).ApplyApproved(ctx, tx, model.FulfilmentScope{Intent: row, Root: *row.FulfilmentRootID}); err != nil {
			return model.FulfilmentProblem(err)
		}
		if err := RecordFulfilment(ctx, tx, row.ID); err != nil {
			return err
		}
		return checkAvailability(ctx, tx, row.ID, w.service.clock(), nil)
	})
}

// requestFulfilDelay grows with the time since the decision.
func requestFulfilDelay(row *ent.Intent, now time.Time) time.Duration {
	return min(max(now.Sub(*row.DecidedAt)/4, requestFulfilMinDelay), requestFulfilMaxDelay)
}

// Name preserves the registration slot of the request workflow module.
func (*Service) Name() string { return "requests" }

func (app *Service) Register(r *registry.Registrar) error {
	return registry.Job(r, app.FulfilWorker(), registry.JobOptions{})
}

func (app *Service) FulfilWorker() *FulfilWorker { return &FulfilWorker{service: app} }
