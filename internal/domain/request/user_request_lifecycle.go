package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

func (app *App) DeclineUserRequest(ctx context.Context, id string, params gen.DeclineUserRequestParams, body *gen.DeclineRequest) (RequestResult, error) {
	return app.finishUserRequest(ctx, id, params.IdempotencyKey, params.IfMatch, "declineUserRequest", request.Declined, body)
}

func (app *App) WithdrawUserRequest(ctx context.Context, id string, params gen.WithdrawUserRequestParams) (RequestResult, error) {
	return app.finishUserRequest(ctx, id, params.IdempotencyKey, params.IfMatch, "withdrawUserRequest", request.Withdrawn, nil)
}

// Both actions end in immutable terminal states. Store only a receipt; after
// re-authorizing a replay, reconstruct its representation from the request.
// This keeps private decline text out of audit and idempotency records.
func (app *App) finishUserRequest(ctx context.Context, id, key, ifMatch, operation string, next request.Status, body *gen.DeclineRequest) (RequestResult, error) {
	var out RequestResult
	var staleTag string
	p := requestPrincipal(ctx)
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, target, err := requestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		return httpapi.WithAuthorizedRequestWrite(p, httpapi.RequestWrite{Operation: operation, Target: target}, func(bool) error {
			if err := requestWriteHeaders(key, ifMatch); err != nil {
				return err
			}
			if body != nil && body.DeclineReason != nil {
				// The contract bounds the text as sent, before the store trims it.
				if _, err := request.NormalizeDeclineReason(body.DeclineReason); err != nil || utf8.RuneCountInString(*body.DeclineReason) > request.MaxDeclineReason {
					return problem(422, "validation_failed", "A decline reason is text of at most 512 characters.")
				}
			}
			receipt, prior, err := lookupRequestReceipt(ctx, tx, p.UserID, key, operation, id, body)
			if err != nil {
				return err
			}
			if prior != nil {
				if request.Status(row.Status) != next {
					return errors.New("request receipt disagrees with terminal state")
				}
				view := requestView{row: row} // Terminal, so it has no fulfilment.
				body, err := view.resource()
				if err != nil {
					return err
				}
				out = RequestResult{Body: &body, ETag: view.tag(), Replayed: true}
				return nil
			}
			view, err := app.requestView(ctx, tx, row)
			if err != nil {
				return err
			}
			if !requestTagMatches(ifMatch, view.tag(), false) {
				staleTag = view.tag()
				return problem(412, "precondition_failed", "Request version has changed.")
			}
			from := request.Status(row.Status)
			if err := request.ValidateTransition(from, next, p.UserID); err != nil {
				return problem(409, "conflict", "Request cannot make this transition.")
			}
			if next == request.Declined {
				var reason *string
				if body != nil {
					reason = body.DeclineReason
				}
				err = repo.DeclineUserRequest(ctx, tx, row.ID, p.UserID, reason)
			} else {
				err = repo.TransitionUserRequest(ctx, tx, row.ID, from, next, p.UserID)
			}
			if err != nil {
				if errors.Is(err, repo.ErrRequestStateConflict) {
					return problem(409, "conflict", "Request state has changed.")
				}
				return err
			}
			current, err := requestRecordQuery(tx.Catalog).Where(intent.IDEQ(row.ID)).Only(ctx)
			if err != nil {
				return err
			}
			event := contract.RequestWithdrawn
			if next == request.Declined {
				event = contract.RequestDeclined
			}
			if err := publishRequestEvent(ctx, tx, event, current, p.UserID, false); err != nil {
				return err
			}
			view = requestView{row: current}
			result, err := view.resource()
			if err != nil {
				return err
			}
			action := "request:update"
			if next == request.Declined {
				action = "request:approve"
			}
			if err := audit.Record(identity.AuditRecord{Action: action, OperationID: operation, TargetType: "request", TargetID: id, Outcome: auditevent.OutcomeOk, Diff: map[string]any{"from": from, "to": next}}); err != nil {
				return err
			}
			if err := receipt.save(ctx, tx, http.StatusOK, json.RawMessage(`{}`)); err != nil {
				return err
			}
			out = RequestResult{Body: &result, ETag: view.tag()}
			return nil
		})
	})
	if err != nil {
		return RequestResult{ETag: staleTag}, requestapi.RecordDenied(ctx, app.AuditDenied, operation, err)
	}
	return out, nil
}

func requestKeyHeader(key string) error {
	if len(key) < 1 || len(key) > 255 || strings.IndexFunc(key, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
		return problem(400, "validation_failed", "Send a printable Idempotency-Key of 1–255 characters.")
	}
	return nil
}

func requestWriteHeaders(key, ifMatch string) error {
	if err := requestKeyHeader(key); err != nil {
		return err
	}
	if ifMatch == "" {
		return problem(428, "precondition_required", "Send the current request ETag in If-Match.")
	}
	return nil
}

type requestReceipt struct{ id, hash string }

func lookupRequestReceipt(ctx context.Context, tx *store.Tx, user, key, operation, id string, body any) (requestReceipt, *ent.Operation, error) {
	payload, err := json.Marshal([]any{operation, id, body})
	if err != nil {
		return requestReceipt{}, nil, err
	}
	receipt := requestReceipt{id: "request:" + identity.TokenHash(user+"\x00"+key), hash: identity.TokenHash(string(payload))}
	prior, err := tx.Catalog.Operation.Get(ctx, receipt.id)
	switch {
	case ent.IsNotFound(err):
		return receipt, nil, nil
	case err != nil:
		return receipt, nil, err
	case time.Since(prior.CreatedAt) >= 24*time.Hour:
		return receipt, nil, tx.Catalog.Operation.DeleteOneID(receipt.id).Exec(ctx)
	case prior.RequestHash != receipt.hash:
		return receipt, nil, problem(422, "idempotency_key_reused", "This key was used for another request.")
	default:
		return receipt, prior, nil
	}
}

func (r requestReceipt) save(ctx context.Context, tx *store.Tx, status int, body json.RawMessage) error {
	return tx.Catalog.Operation.Create().SetID(r.id).SetRequestHash(r.hash).SetStatus(status).SetResponse(body).Exec(ctx)
}
