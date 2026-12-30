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
			if err := requestWriteHeaders(params.IdempotencyKey, params.Matches); err != nil {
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
			if !params.Matches(app.tag(view)) {
				staleTag = app.tag(view)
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
			current, err := app.approveAndFulfil(ctx, tx, row, p.UserID, "request:approve")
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
			result = RequestResult{Body: &resource, ETag: app.tag(view)}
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
func (app *Service) approveAndFulfil(ctx context.Context, tx *store.Tx, row *ent.Intent, actor, permission string) (*ent.Intent, error) {
	kind := app.kindForIntent(row)
	scope := request.FulfilmentScope{Intent: row}
	var err error
	if repo.IsMovie(row) || row.EntityID != nil {
		scope, err = kind.ResolveApproval(ctx, tx, row)
	}
	if err != nil {
		return nil, err
	}
	err = kind.ApplyPending(ctx, tx, scope)
	var waiting *request.DeferredFulfilment
	if errors.As(err, &waiting) {
		err = nil
	}
	if err != nil {
		return nil, request.FulfilmentProblem(err)
	}
	if err := repo.TransitionUserRequest(ctx, tx, row.ID, request.Pending, request.Approved, actor); err != nil {
		if errors.Is(err, repo.ErrRequestStateConflict) {
			return nil, problem(409, "conflict", "Request state has changed.")
		}
		return nil, err
	}
	if waiting != nil {
		err = app.deferRequestFulfilment(ctx, tx, row.ID, scope.Root, waiting.Reason, actor, permission)
	} else {
		err = RecordFulfilment(ctx, tx, row.ID)
	}
	if err != nil {
		return nil, err
	}
	if err := checkAvailability(ctx, tx, row.ID, app.clock(), nil); err != nil {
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
