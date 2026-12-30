package request

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

// FulfilmentNotified reports whether this job already published its blocked event.
func FulfilmentNotified(job *rivertype.JobRow) bool {
	var output requestFulfilOutput
	return json.Unmarshal(job.Output(), &output) == nil && output.Notified
}

// notifyBlockedFulfilment publishes that the running job found its request
// blocked. The event and the job's record of it commit together, so a crash
// before River stores the outcome of the run does not repeat the event.
func (app *Service) NotifyBlockedFulfilment(ctx context.Context, job *rivertype.JobRow, id int64, reason model.RequestFulfilmentReason) error {
	return app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := app.store.CheckAttempt(ctx, tx, job); err != nil {
			return err
		}
		row, err := waitingRequest(ctx, tx.Catalog, id)
		if err != nil {
			return err
		}
		if err := publishFulfilmentFailure(ctx, tx, row, reason); err != nil {
			return err
		}
		_, err = app.store.Queue.JobUpdateTx(ctx, tx.SQL, job.ID, &river.JobUpdateParams{Output: requestFulfilOutput{Reason: reason, Notified: true}})
		return err
	})
}

// notifyDiscardedFulfilment publishes that a request has stopped because River
// discarded its job. River does that outside of our transactions, so the
// notification service reads it from the job table, up to a minute later. By
// then the request may be withdrawn, or have a job that replaces this one.
func (app *Service) NotifyDiscardedFulfilment(ctx context.Context, tx *store.Tx, job *rivertype.JobRow) error {
	var args FulfilArgs
	if err := json.Unmarshal(job.EncodedArgs, &args); err != nil {
		return nil // It names no request, and must not hold up other jobs.
	}
	row, err := waitingRequest(ctx, tx.Catalog, args.RequestID)
	if errors.Is(err, errFulfilmentMoot) {
		return nil
	}
	if err != nil {
		return err
	}
	views, err := app.requestProgressRows(ctx, tx, []*ent.Intent{row})
	if err != nil {
		return err
	}
	if f := views[0]; *f.Reason != model.RequestFulfilmentReasonJobDiscarded || *f.JobId != strconv.FormatInt(job.ID, 10) {
		return nil
	}
	return publishFulfilmentFailure(ctx, tx, row, model.RequestFulfilmentReasonJobDiscarded)
}

// publishFulfilmentFailure names the request and the reason code that its
// readers can see. It holds no title, root, path or error text.
func publishFulfilmentFailure(ctx context.Context, tx *store.Tx, row *ent.Intent, reason model.RequestFulfilmentReason) error {
	id, state, severity := strconv.FormatInt(row.ID, 10), FulfilmentState(reason), "warning"
	if state == RequestFulfilmentStopped {
		severity = "error"
	}
	data, err := json.Marshal(NotificationRequestFulfilmentData{RequestId: id, State: state, Reason: reason})
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", contract.RequestFulfilmentFailed, contract.Source{
		Actor:   contract.Actor{Type: "system", ID: FulfilArgs{}.Kind()},
		Subject: contract.Subject{Kind: "request", ID: id, Slot: row.SlotDefinitionID},
		OwnerID: repo.RequesterOf(row), Severity: severity, Data: data,
	})
}

// requestAudience lets a connection's owner receive events about a request
// they may read where its target is now. request.fulfilment_failed also needs
// the request to be approved and unfulfilled. It is checked again at delivery.
func (app *Service) Audience(ctx context.Context, catalog *ent.Client, principal access.Principal, kind, subject string) (bool, error) {
	id, err := strconv.ParseInt(subject, 10, 64)
	if err != nil {
		return false, err
	}
	query := RecordQuery(catalog).Where(intent.IDEQ(id))
	if kind == contract.RequestFulfilmentFailed {
		query.Where(intent.StatusEQ(intent.StatusApproved), intent.FulfilledAtIsNil())
	}
	row, err := query.Only(ctx)
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if kind == contract.RequestAvailable && repo.RequesterOf(row) != principal.UserID {
		return false, nil
	}
	target, err := TargetForRow(ctx, catalog, app.store.IsPostgres(), row)
	if err != nil {
		return false, err
	}
	err = AuthorizeRequestRead(principal, target)
	if errors.As(err, new(*access.Denial)) {
		return false, nil
	}
	return err == nil, err
}

// publishRequestEvent publishes a request lifecycle event in tx (DOM-117). The
// payload names the request, its status, media kind and slot.
