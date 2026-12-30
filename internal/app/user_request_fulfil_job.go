package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

const (
	requestFulfilVersion  = 1
	requestFulfilMinDelay = time.Minute
	requestFulfilMaxDelay = 15 * time.Minute
)

// deferredFulfilment is a conflict that ends without another decision: a stub
// becomes complete, or an unavailable root returns. Callers that cannot wait
// report its problem.
type deferredFulfilment struct {
	*httpapi.Problem
	reason gen.RequestFulfilmentReason
}

func (e *deferredFulfilment) Unwrap() error { return e.Problem }

func deferFulfilment(reason gen.RequestFulfilmentReason, detail string) error {
	return &deferredFulfilment{&httpapi.Problem{Status: 409, Code: "conflict", Detail: detail}, reason}
}

// blockedFulfilment is a conflict that lasts until someone changes the library
// or the catalog, so approval refuses it.
type blockedFulfilment struct {
	*httpapi.Problem
	reason gen.RequestFulfilmentReason
}

func (e *blockedFulfilment) Unwrap() error { return e.Problem }

func blockFulfilment(reason gen.RequestFulfilmentReason, detail string) error {
	return &blockedFulfilment{&httpapi.Problem{Status: 409, Code: "conflict", Detail: detail}, reason}
}

// fulfilmentReason classifies an error of a fulfilment attempt. It is false for
// unexpected errors, which River retries.
func fulfilmentReason(err error) (gen.RequestFulfilmentReason, bool) {
	var waiting *deferredFulfilment
	var blocked *blockedFulfilment
	switch {
	case errors.As(err, &waiting):
		return waiting.reason, true
	case errors.As(err, &blocked):
		return blocked.reason, true
	case errors.As(err, new(*httpapi.Problem)):
		return gen.RequestFulfilmentReasonUnsupportedRequest, true
	default:
		return gen.RequestFulfilmentReasonTemporaryError, false
	}
}

// requestFulfilOutput is the job's River output: why its last run did not
// fulfil the request. River stores it together with the outcome of the run.
type requestFulfilOutput struct {
	Reason gen.RequestFulfilmentReason `json:"reason"`
	// Notified means that the job has published that it is blocked. Later runs
	// keep it, so that a job which stays or gets blocked again does not repeat it.
	Notified bool `json:"notified,omitempty"`
}

// requestFulfilMetadata is what a job is queued with. A job without RetriedBy
// was queued by the decision.
type requestFulfilMetadata struct {
	Output     requestFulfilOutput `json:"output"` // rivertype.MetadataKeyOutput
	RetriedBy  string              `json:"retriedBy,omitempty"`
	Creator    string              `json:"job_creator,omitempty"`
	Permission string              `json:"job_permission,omitempty"`
}

// requestFulfilArgs identifies an approved request (DOM-068). Everything else is
// read from the request, so the arguments are also its uniqueness key.
type requestFulfilArgs struct {
	Version   int   `json:"version"`
	RequestID int64 `json:"requestId,string"`
}

func (requestFulfilArgs) Kind() string { return "request_fulfil" }

// InsertOpts allows one unfinished job per request. Waiting is a snooze, which
// uses no attempt; the attempts are for unexpected errors and interrupted runs.
func (requestFulfilArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 25, UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRetryable, rivertype.JobStateScheduled, rivertype.JobStateRunning,
	}}}
}

// deferRequestFulfilment records the authorized root of a request approved in
// this transaction and queues its job, which starts with the reason for waiting.
func (app *App) deferRequestFulfilment(ctx context.Context, tx *store.Tx, id int64, root string, reason gen.RequestFulfilmentReason) error {
	n, err := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved),
		intent.FulfilledAtIsNil(), intent.FulfilmentRootIDIsNil()).SetFulfilmentRootID(root).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("could not defer request fulfilment")
	}
	_, err = app.queueRequestFulfilment(ctx, tx, id, requestFulfilMetadata{Output: requestFulfilOutput{Reason: reason}})
	return err
}

// queueRequestFulfilment reports false if the request already has a job that
// has not finished. River's unique key decides that.
func (app *App) queueRequestFulfilment(ctx context.Context, tx *store.Tx, id int64, metadata requestFulfilMetadata) (bool, error) {
	switch httpapi.RequestMetaFrom(ctx).Operation {
	case "createUserRequest":
		metadata.Permission = "request:create"
	case "approveUserRequest", "retryUserRequest":
		metadata.Permission = "request:approve"
	}
	if metadata.Permission != "" {
		metadata.Creator = requestPrincipal(ctx).UserID
	}
	raw, err := json.Marshal(metadata)
	if err != nil {
		return false, err
	}
	inserted, err := app.store.Queue.InsertTx(ctx, tx.SQL, requestFulfilArgs{Version: requestFulfilVersion, RequestID: id},
		&river.InsertOpts{ScheduledAt: time.Now().UTC().Add(requestFulfilMinDelay), Metadata: raw})
	if err != nil {
		return false, err
	}
	return !inserted.UniqueSkippedAsDuplicate, nil
}

// errFulfilmentMoot means that a job has nothing left to do, or can never do it.
var errFulfilmentMoot = errors.New("the request is not waiting to be fulfilled")

func waitingRequest(ctx context.Context, c *ent.Client, id int64) (*ent.Intent, error) {
	row, err := requestRecordQuery(c).Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved),
		intent.FulfilledAtIsNil(), intent.FulfilmentRootIDNotNil()).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, errFulfilmentMoot
	}
	return row, err
}

type requestFulfilWorker struct {
	river.WorkerDefaults[requestFulfilArgs]
	app *App
}

func (*requestFulfilWorker) Timeout(*river.Job[requestFulfilArgs]) time.Duration {
	return 30 * time.Second
}

// Work fulfils an approved request in the root that its approver was authorized
// for. The effects, the stamp and the job's completion commit together. While
// anything refuses the request, the job waits without effects and tries again,
// because DOM-067 has no failed state. A withdrawal ends it.
func (w *requestFulfilWorker) Work(ctx context.Context, job *river.Job[requestFulfilArgs]) error {
	if job.Args.Version != requestFulfilVersion {
		return river.JobCancel(errors.New("unknown request fulfilment version"))
	}
	db := w.app.store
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
	reason, known := fulfilmentReason(err)
	output := requestFulfilOutput{Reason: reason, Notified: fulfilmentNotified(job.JobRow)}
	if reasonState(reason) == gen.RequestFulfilmentBlocked && !output.Notified {
		notifyErr := w.app.notifyBlockedFulfilment(ctx, job.JobRow, job.Args.RequestID, reason)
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

func (w *requestFulfilWorker) fulfil(ctx context.Context, job *river.Job[requestFulfilArgs], root string) error {
	db := w.app.store
	// Check the root before the write transaction, which a mount that does not
	// respond would otherwise hold open on every attempt.
	folder, err := db.Catalog.RootFolder.Get(ctx, root)
	if ent.IsNotFound(err) {
		return blockFulfilment(gen.RequestFulfilmentReasonPlacementChanged, "The library root no longer exists.")
	}
	if err != nil {
		return err
	}
	if issue, _ := inspectRoot(folder); issue != "" {
		return deferFulfilment(gen.RequestFulfilmentReasonStorageUnavailable, "The library root is unavailable.")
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
		if err := w.app.fulfilApprovedRequest(ctx, tx, row, *row.FulfilmentRootID); err != nil {
			return requestFulfilmentProblem(err)
		}
		return recordRequestFulfilment(ctx, tx, row.ID)
	})
}

// requestFulfilDelay grows with the time since the decision.
func requestFulfilDelay(row *ent.Intent, now time.Time) time.Duration {
	return min(max(now.Sub(*row.DecidedAt)/4, requestFulfilMinDelay), requestFulfilMaxDelay)
}
