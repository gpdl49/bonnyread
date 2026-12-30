package request

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

// RetryUserRequest queues one job for an approved request whose fulfilment has
// stopped, because its job was discarded or no longer exists. It changes nothing
// in the library, and nothing on the request except its version. The job uses
// the root that the request was approved for, so the caller must be authorized
// there as well as where the series is now.
func (app *Service) RetryUserRequest(ctx context.Context, p access.Principal, id string, params WriteConditions) (RequestResult, error) {
	const op = "retryUserRequest"
	var result RequestResult
	var staleTag string

	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, target, err := RequestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := AuthorizeRequestRead(p, target); err != nil {
			return err
		}
		write := RequestWrite{Operation: op, Target: target}
		if row.FulfilmentRootID != nil {
			groups, err := identity.RootLibraryGroups(ctx, tx.Catalog, []string{*row.FulfilmentRootID})
			if err != nil {
				return err
			}
			write.Replacement = &access.Target{Kind: target.Kind, LibraryGroups: groups}
		}
		return withAuthorizedRequestWrite(p, write, func(bool) error {
			if err := requestWriteHeaders(params.IdempotencyKey, params.Matches); err != nil {
				return err
			}
			receipt, prior, err := lookupRequestReceipt(ctx, tx, p.UserID, params.IdempotencyKey, op, id, nil)
			if err != nil {
				return err
			}
			if prior != nil {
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
			live := problem(409, "conflict", "This request still has a fulfilment job.")
			switch {
			case row.Status != intent.StatusApproved || row.FulfilledAt != nil:
				return problem(409, "conflict", "Only an approved request that is not fulfilled can be retried.")
			case view.fulfilment.State != RequestFulfilmentStopped:
				return live
			case row.FulfilmentRootID == nil || (row.EntityID == nil && !repo.IsMovie(row)):
				return problem(409, "conflict", "This request has no stored fulfilment plan. Withdraw it and request again.")
			}
			reason, err := app.kindForIntent(row).CheckRetry(ctx, tx, model.FulfilmentScope{Intent: row, Root: *row.FulfilmentRootID})
			if err != nil {
				return err
			}
			// A new version, so that an ETag from before this retry stays stale
			// even if the replacement job stops for the same reason.
			n, err := tx.Catalog.Intent.Update().Where(intent.IDEQ(row.ID), intent.StatusEQ(intent.StatusApproved),
				intent.FulfilledAtIsNil(), intent.FulfilmentRootIDEQ(*row.FulfilmentRootID)).SetUpdatedAt(time.Now().UTC()).Save(ctx)
			if err != nil {
				return err
			}
			if n != 1 {
				return errors.New("could not retry request fulfilment")
			}
			queued, err := app.queueFulfilment(ctx, tx, row.ID, reason, p.UserID, "request:approve", p.UserID)
			if err != nil {
				return err
			}
			if !queued {
				return live
			}
			current, err := RecordQuery(tx.Catalog).Where(intent.IDEQ(row.ID)).Only(ctx)
			if err != nil {
				return err
			}
			stopped := *view.fulfilment.Reason
			if view, err = app.requestView(ctx, tx, current); err != nil {
				return err
			}
			resource, err := view.resource()
			if err != nil {
				return err
			}
			result = RequestResult{Body: &resource, ETag: app.tag(view)}
			if err := audit.Record(identity.AuditRecord{Action: "request:approve", OperationID: op, TargetType: "request", TargetID: id, Outcome: auditevent.OutcomeOk,
				Diff: map[string]any{"from": stopped, "to": reason, "jobId": *view.fulfilment.JobId}}); err != nil {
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
