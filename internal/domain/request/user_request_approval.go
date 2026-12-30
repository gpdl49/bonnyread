package request

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

// ApproveUserRequest approves and fulfils a request in one transaction, or
// approves it and queues its fulfilment if it has to wait (DOM-068). Series
// and season requests run the TV executor with the choices stored on the request.
// Single-episode requests can no longer be created. A stored one still monitors
// only its own episode, in an already configured series placement.
func (app *Service) ApproveUserRequest(ctx context.Context, p access.Principal, id string, params WriteConditions, body *ApproveRequest) (RequestResult, error) {
	const op = "approveUserRequest"
	var result RequestResult
	var staleTag string

	bypass := body != nil && body.BypassQuota != nil && *body.BypassQuota
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, target, err := RequestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		return withAuthorizedRequestWrite(p, RequestWrite{Operation: op, Target: target, BypassQuota: bypass}, func(bool) error {
			if err := requestWriteHeaders(params.IdempotencyKey, params.IfMatch); err != nil {
				return err
			}
			if body != nil && body.SlotId != nil && *body.SlotId != row.SlotDefinitionID {
				return problem(409, "conflict", "Approval with a slot change is unavailable.")
			}
			receipt, prior, err := lookupRequestReceipt(ctx, tx, p.UserID, params.IdempotencyKey, op, id, body)
			if err != nil {
				return err
			}
			if prior != nil {
				// Approved requests can subsequently be withdrawn. Replay the original response.
				if err := json.Unmarshal(prior.Response, &result); err != nil {
					return err
				}
				result.Replayed = true
				return nil
			}
			view, err := app.requestView(ctx, tx, row)
			if err != nil {
				return err
			}
			if !requestTagMatches(params.IfMatch, view.tag(), false) {
				staleTag = view.tag()
				return problem(412, "precondition_failed", "Request version has changed.")
			}
			if request.Status(row.Status) != request.Pending {
				return problem(409, "conflict", "Only pending requests can be approved.")
			}
			if bypass {
				if err := repo.BypassUserRequestQuota(ctx, tx, row.ID); err != nil {
					return err
				}
			}
			current, err := app.approveAndFulfil(ctx, tx, row, p.UserID)
			if err != nil {
				return err
			}
			if err := publishRequestEvent(ctx, tx, contract.RequestApproved, current, p.UserID, false); err != nil {
				return err
			}
			if view, err = app.requestView(ctx, tx, current); err != nil {
				return err
			}
			resource, err := view.resource()
			if err != nil {
				return err
			}
			result = RequestResult{Body: &resource, ETag: view.tag()}
			if err := audit.Record(identity.AuditRecord{Action: "request:approve", OperationID: op, TargetType: "request", TargetID: id, Outcome: auditevent.OutcomeOk,
				Diff: map[string]any{"from": request.Pending, "to": request.Approved, "fulfilled": current.FulfilledAt != nil, "bypassQuota": bypass}}); err != nil {
				return err
			}
			snapshot, err := json.Marshal(result)
			if err != nil {
				return err
			}
			return receipt.save(ctx, tx, http.StatusOK, snapshot)
		})
	})
	if err != nil {
		return RequestResult{ETag: staleTag}, err
	}
	return result, nil
}

// approveAndFulfil applies a pending request, approves it as actor and stamps
// its fulfilment, for a decision or an auto-approval. The caller has authorized
// actor and must return any error, so that no part of this is kept.
//
// A series or season request whose catalog scope still has stubs, or a movie,
// series or season request whose root is unavailable, is approved without a
// stamp. Its job commits with it.
func (app *Service) approveAndFulfil(ctx context.Context, tx *store.Tx, row *ent.Intent, actor string) (*ent.Intent, error) {
	root, err := app.kinds.ApplyPending(ctx, tx, FulfilmentScope{Intent: row})
	var waiting *DeferredFulfilment
	if errors.As(err, &waiting) {
		err = nil
	}
	if err != nil {
		return nil, FulfilmentProblem(err)
	}
	if err := repo.TransitionUserRequest(ctx, tx, row.ID, request.Pending, request.Approved, actor); err != nil {
		if errors.Is(err, repo.ErrRequestStateConflict) {
			return nil, problem(409, "conflict", "Request state has changed.")
		}
		return nil, err
	}
	if waiting != nil {
		err = app.deferRequestFulfilment(ctx, tx, row.ID, root, waiting.Reason)
	} else {
		err = RecordFulfilment(ctx, tx, row.ID)
	}
	if err != nil {
		return nil, err
	}
	return RecordQuery(tx.Catalog).Where(intent.IDEQ(row.ID)).Only(ctx)
}

// Stamp only after the monitoring effect and decision have succeeded. A
// withdrawn fulfilled request retains its stamp as historical attribution.
func RecordFulfilment(ctx context.Context, tx *store.Tx, id int64) error {
	n, err := tx.Catalog.Intent.Update().Where(intent.IDEQ(id), intent.StatusEQ(intent.StatusApproved), intent.FulfilledAtIsNil()).
		SetFulfilledAt(time.Now().UTC()).Save(ctx)
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("could not record request fulfilment")
	}
	return nil
}

// FulfilmentProblem reports a request that cannot be fulfilled now as a
// conflict. The transaction rolls back, so a stored request stays pending and
// an auto-approved one is not created.
func FulfilmentProblem(err error) error {
	var p *access.Denial
	switch {
	case errors.As(err, &p) && p.Status == http.StatusUnprocessableEntity:
		return problem(409, "conflict", p.Detail)
	case errors.Is(err, store.ErrTVFollowConflict):
		return BlockFulfilment(RequestFulfilmentReasonMonitoringConflict, "An existing follow of this series or season has a different policy.")
	case errors.Is(err, store.ErrTVMonitoringRootUnavailable), errors.Is(err, store.ErrTVMonitoringSlotUnavailable),
		errors.Is(err, store.ErrTVMonitoringProfileUnavailable), errors.Is(err, store.ErrTVMonitoringPathInvalid),
		errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return BlockFulfilment(RequestFulfilmentReasonPlacementInvalid, "The series placement needs a valid root, slot, quality profile and path.")
	default:
		return err
	}
}
