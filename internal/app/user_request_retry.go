package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
)

// RetryUserRequest queues one job for an approved request whose fulfilment has
// stopped, because its job was discarded or no longer exists. It changes nothing
// in the library, and nothing on the request except its version. The job uses
// the root that the request was approved for, so the caller must be authorized
// there as well as where the series is now.
func (app *App) RetryUserRequest(ctx context.Context, id string, params gen.RetryUserRequestParams) (RequestResult, error) {
	const op = "retryUserRequest"
	var result RequestResult
	var staleTag string
	p := requestPrincipal(ctx)
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, target, err := requestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := httpapi.AuthorizeRequestRead(p, target); err != nil {
			return err
		}
		write := httpapi.RequestWrite{Operation: op, Target: target}
		if row.FulfilmentRootID != nil {
			groups, err := identity.RootLibraryGroups(ctx, tx.Catalog, []string{*row.FulfilmentRootID})
			if err != nil {
				return err
			}
			write.Replacement = &access.Target{Kind: target.Kind, LibraryGroups: groups}
		}
		return httpapi.WithAuthorizedRequestWrite(p, write, func(bool) error {
			if err := requestWriteHeaders(params.IdempotencyKey, params.IfMatch); err != nil {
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
			if !requestTagMatches(params.IfMatch, view.tag(), false) {
				staleTag = view.tag()
				return problem(412, "precondition_failed", "Request version has changed.")
			}
			live := problem(409, "conflict", "This request still has a fulfilment job.")
			switch {
			case row.Status != intent.StatusApproved || row.FulfilledAt != nil:
				return problem(409, "conflict", "Only an approved request that is not fulfilled can be retried.")
			case view.fulfilment.State != gen.RequestFulfilmentStopped:
				return live
			case row.FulfilmentRootID == nil || (row.EntityID == nil && !isMovieRequest(row)):
				return problem(409, "conflict", "This request has no stored fulfilment plan. Withdraw it and request again.")
			}
			reason, err := checkRequestRetry(ctx, tx, row)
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
			queued, err := app.queueRequestFulfilment(ctx, tx, row.ID, requestFulfilMetadata{Output: requestFulfilOutput{Reason: reason}, RetriedBy: p.UserID})
			if err != nil {
				return err
			}
			if !queued {
				return live
			}
			current, err := requestRecordQuery(tx.Catalog).Where(intent.IDEQ(row.ID)).Only(ctx)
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
			result = RequestResult{Body: &resource, ETag: view.tag()}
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
		return RequestResult{ETag: staleTag}, requestapi.RecordDenied(ctx, app.AuditDenied, op, err)
	}
	return result, nil
}

// checkRequestRetry reads whether a job could fulfil the request now or by
// waiting, and returns the reason to report until it runs. It refuses what only
// a change to the library or catalog resolves. The job checks everything again.
func checkRequestRetry(ctx context.Context, tx *store.Tx, row *ent.Intent) (gen.RequestFulfilmentReason, error) {
	reason := gen.RequestFulfilmentReasonQueued
	var waiting *deferredFulfilment
	if isMovieRequest(row) {
		plan, err := store.PlanRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID)
		switch {
		case err != nil:
			return "", movieFulfilmentProblem(err)
		case plan.RootFolderID != *row.FulfilmentRootID:
			return "", blockFulfilment(gen.RequestFulfilmentReasonPlacementChanged, "The movie is no longer in the library root that this request was approved for.")
		case plan.Paused:
			return "", blockFulfilment(gen.RequestFulfilmentReasonPlacementPaused, "The movie placement is paused.")
		}
		folder, err := tx.Catalog.RootFolder.Get(ctx, plan.RootFolderID)
		if err != nil {
			return "", err
		}
		if issue, _ := inspectRoot(folder); issue != "" {
			reason = gen.RequestFulfilmentReasonStorageUnavailable
		}
		return reason, nil
	}
	_, plan, err := storedTVRequestPlan(ctx, tx, row)
	if errors.As(err, &waiting) {
		// Its seasons are unknown until the metadata is complete.
		target, targetErr := tx.Catalog.Entity.Get(ctx, *row.EntityID)
		if targetErr != nil {
			return "", targetErr
		}
		reason, plan, err = waiting.reason, &tvRequestPlan{SeriesID: requestSeriesID(target), SlotID: row.SlotDefinitionID}, nil
	}
	if err != nil {
		return "", requestFulfilmentProblem(err)
	}
	_, err = resolveRequestTVPlacement(ctx, tx, plan, *row.FulfilmentRootID)
	var blocked *blockedFulfilment
	switch {
	case errors.As(err, &waiting):
		reason = waiting.reason
	case errors.As(err, &blocked) && blocked.reason == gen.RequestFulfilmentReasonPlacementChanged:
		return "", blockFulfilment(gen.RequestFulfilmentReasonPlacementChanged, "The series is no longer in the library root that this request was approved for.")
	case err != nil:
		return "", requestFulfilmentProblem(err)
	}
	var followed []int64
	if plan.FollowSeries {
		followed = append(followed, plan.SeriesID)
	}
	for _, season := range plan.Seasons {
		followed = append(followed, season.SeasonID)
	}
	conflict, err := tx.Catalog.Follow.Query().Where(follow.EntityIDIn(followed...), follow.SlotDefinitionIDEQ(plan.SlotID),
		follow.Or(follow.AdmissionNEQ(follow.AdmissionAll), follow.MonitorNEQ(follow.MonitorAll))).Exist(ctx)
	if err != nil {
		return "", err
	}
	if conflict {
		return "", requestFulfilmentProblem(store.ErrTVFollowConflict)
	}
	return reason, nil
}
