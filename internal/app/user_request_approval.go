package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"net/http"
	"strconv"
	"time"

	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// ApproveUserRequest approves and fulfils a request in one transaction, or
// approves it and queues its fulfilment if it has to wait (DOM-068). Series
// and season requests run the TV executor with the choices stored on the request.
// Single-episode requests can no longer be created. A stored one still monitors
// only its own episode, in an already configured series placement.
func (app *App) ApproveUserRequest(ctx context.Context, id string, params gen.ApproveUserRequestParams, body *gen.ApproveRequest) (RequestResult, error) {
	const op = "approveUserRequest"
	var result RequestResult
	var staleTag string
	p := requestPrincipal(ctx)
	bypass := body != nil && body.BypassQuota != nil && *body.BypassQuota
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		row, target, err := requestRow(ctx, tx, id)
		if err != nil {
			return err
		}
		return httpapi.WithAuthorizedRequestWrite(p, httpapi.RequestWrite{Operation: op, Target: target, BypassQuota: bypass}, func(bool) error {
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
		return RequestResult{ETag: staleTag}, requestapi.RecordDenied(ctx, app.AuditDenied, op, err)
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
func (app *App) approveAndFulfil(ctx context.Context, tx *store.Tx, row *ent.Intent, actor string) (*ent.Intent, error) {
	var err error
	var root string
	var waiting *deferredFulfilment
	if isMovieRequest(row) {
		if root, err = approvedMovieRoot(ctx, tx, row); err == nil {
			err = app.fulfilRequestedMovie(ctx, tx, row, root)
			if errors.As(err, &waiting) {
				err = nil
			}
		}
	} else if row.EntityID != nil {
		var seriesID int64
		if seriesID, root, err = approvedRequestRoot(ctx, tx, row); err != nil {
			return nil, err
		}
		err = app.fulfilRequestedTVScope(ctx, tx, row, root)
		if errors.As(err, &waiting) {
			// The plan may have stopped before the placement was checked.
			_, err = resolveRequestTVPlacement(ctx, tx, &tvRequestPlan{SeriesID: seriesID, SlotID: row.SlotDefinitionID}, root)
			if errors.As(err, new(*deferredFulfilment)) {
				err = nil
			}
		}
	} else {
		err = fulfilRequestedEpisode(ctx, tx, row)
	}
	if err != nil {
		return nil, requestFulfilmentProblem(err)
	}
	if err := repo.TransitionUserRequest(ctx, tx, row.ID, request.Pending, request.Approved, actor); err != nil {
		if errors.Is(err, repo.ErrRequestStateConflict) {
			return nil, problem(409, "conflict", "Request state has changed.")
		}
		return nil, err
	}
	if waiting != nil {
		err = app.deferRequestFulfilment(ctx, tx, row.ID, root, waiting.reason)
	} else {
		err = recordRequestFulfilment(ctx, tx, row.ID)
	}
	if err != nil {
		return nil, err
	}
	return requestRecordQuery(tx.Catalog).Where(intent.IDEQ(row.ID)).Only(ctx)
}

// approvedRequestRoot returns the series of a request and the root that its
// fulfilment may use. The approver was authorized for the library groups of the
// series' current root, or without a library restriction if it has none.
func approvedRequestRoot(ctx context.Context, tx *store.Tx, row *ent.Intent) (int64, string, error) {
	target, err := tx.Catalog.Entity.Get(ctx, *row.EntityID)
	if err != nil {
		return 0, "", err
	}
	seriesID := requestSeriesID(target)
	root, err := requestSeriesRoot(ctx, tx, seriesID, row.SlotDefinitionID)
	if err == nil && root == "" {
		root = tvMonitoringRootID
	}
	return seriesID, root, err
}

func requestSeriesID(target *ent.Entity) int64 {
	if target.Kind == entity.KindSeason && target.ParentID != nil {
		return *target.ParentID
	}
	return target.ID
}

// fulfilRequestedTVScope applies a series or season request in root only. A
// deferred error means that nothing was written.
func (app *App) fulfilRequestedTVScope(ctx context.Context, tx *store.Tx, row *ent.Intent, root string) error {
	intent, plan, err := storedTVRequestPlan(ctx, tx, row)
	if err != nil {
		return err
	}
	// Follows created here do not search for new episodes. An existing Follow
	// keeps its own setting.
	searches, err := executeTVRequestPlan(ctx, tx, intent, plan, tvRequestExecutionOptions{Preset: plan.Preset, SearchOnFulfil: plan.SearchOnFulfil, AuthorizedRootID: root})
	if err != nil {
		return err
	}
	for _, target := range searches {
		if err := app.queueRequestTVSearch(ctx, tx, target.ItemSlotID); err != nil {
			return err
		}
	}
	return nil
}

// storedTVRequestPlan plans a series or season request with the choices stored
// on it. It only reads.
func storedTVRequestPlan(ctx context.Context, tx *store.Tx, row *ent.Intent) (intent request.Intent, plan *tvRequestPlan, err error) {
	if row.Preset == nil {
		return intent, nil, problem(409, "conflict", "This request predates stored fulfilment choices. Withdraw it and request again.")
	}
	scope := request.Scope{Kind: row.Edges.SlotDefinition.MediaKind, SlotID: row.SlotDefinitionID, EntityID: *row.EntityID, IncludeSpecials: row.IncludeSpecials}
	for _, child := range row.Edges.Scope {
		scope.ChildEntityIDs = append(scope.ChildEntityIDs, child.EntityID)
	}
	if scope.Kind != "tv" {
		return intent, nil, problem(409, "conflict", "Only TV requests can be fulfilled.")
	}
	if intent, err = request.New(requesterOf(row), scope); err != nil {
		return intent, nil, err
	}
	if plan, err = planTVRequest(ctx, tx, intent, string(*row.Preset), row.SearchOnFulfil); err != nil {
		return intent, nil, err
	}
	if len(plan.Seasons) == 0 {
		return intent, nil, problem(409, "conflict", "The series has no known seasons to fulfil.")
	}
	return intent, plan, nil
}

// requestFulfilmentProblem reports a request that cannot be fulfilled now as a
// conflict. The transaction rolls back, so a stored request stays pending and
// an auto-approved one is not created.
func requestFulfilmentProblem(err error) error {
	var p *httpapi.Problem
	switch {
	case errors.As(err, &p) && p.Status == http.StatusUnprocessableEntity:
		return problem(409, "conflict", p.Detail)
	case errors.Is(err, store.ErrTVFollowConflict):
		return blockFulfilment(gen.RequestFulfilmentReasonMonitoringConflict, "An existing follow of this series or season has a different policy.")
	case errors.Is(err, store.ErrTVMonitoringRootUnavailable), errors.Is(err, store.ErrTVMonitoringSlotUnavailable),
		errors.Is(err, store.ErrTVMonitoringProfileUnavailable), errors.Is(err, store.ErrTVMonitoringPathInvalid),
		errors.Is(err, store.ErrTVRootKindMismatch), errors.Is(err, store.ErrTVRootSlotMismatch):
		return blockFulfilment(gen.RequestFulfilmentReasonPlacementInvalid, "The series placement needs a valid root, slot, quality profile and path.")
	default:
		return err
	}
}

func fulfilRequestedEpisode(ctx context.Context, tx *store.Tx, row *ent.Intent) error {
	if row.ItemID == nil || row.SlotDefinitionID != tvMonitoringSlotID || row.Edges.SlotDefinition.MediaKind != "tv" || row.IncludeSpecials || len(row.Edges.Scope) != 0 {
		return problem(409, "conflict", "This request has no supported episode fulfilment plan.")
	}
	episode, err := tx.Catalog.EpisodeInfo.Query().Where(episodeinfo.IDEQ(*row.ItemID), episodeinfo.UnverifiedSceneEQ(false), episodeinfo.SeasonNumberGT(0), episodeinfo.EpisodeNumberGT(0),
		episodeinfo.HasItemWith(item.KindEQ(item.KindEpisode), item.CatalogStateEQ(item.CatalogStateComplete)),
		episodeinfo.HasSeasonWith(entity.KindEQ(entity.KindSeason), entity.CatalogStateEQ(entity.CatalogStateComplete),
			entity.HasParentWith(entity.KindEQ(entity.KindSeries), entity.CatalogStateEQ(entity.CatalogStateComplete)))).
		WithItem().WithSeason().Only(ctx)
	if ent.IsNotFound(err) {
		return problem(409, "conflict", "A complete episode with verified standard numbering is required.")
	}
	if err != nil {
		return err
	}
	season := episode.Edges.Season
	if season.ParentID == nil || season.Number == nil || *season.Number != episode.SeasonNumber || episode.Edges.Item.ContainerID == nil || *episode.Edges.Item.ContainerID != season.ID {
		return problem(409, "conflict", "Episode catalog membership is inconsistent.")
	}
	placement, err := tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(row.SlotDefinitionID), titleslot.MonitoredEQ(true),
		titleslot.HasTitleWith(title.EntityIDEQ(*season.ParentID), title.KindEQ(title.KindSeries), title.MediaKindEQ(title.MediaKindTv), title.SeriesTypeEQ(title.SeriesTypeStandard))).WithRootFolder().Only(ctx)
	if ent.IsNotFound(err) {
		return problem(409, "conflict", "The standard series needs an existing monitored placement for this slot.")
	}
	if err != nil {
		return err
	}
	input := store.TVMonitoringInput{EpisodeID: episode.ID, SeriesID: *season.ParentID, Monitored: true, SlotDefinitionID: row.SlotDefinitionID,
		RootFolderID: placement.RootFolderID, QualityProfileID: placement.QualityProfileID, Path: placement.Path}
	if issue, _ := inspectRoot(placement.Edges.RootFolder); issue != "" {
		return problem(409, "conflict", "The series root is unavailable.")
	}
	if err := tx.ValidateTVMonitoringBindings(ctx, input); err != nil {
		return err
	}
	_, err = monitorRequestedEpisode(ctx, tx, input, placement.ID)
	return err
}

// monitorRequestedEpisode uses a placement validated in the same transaction.
func monitorRequestedEpisode(ctx context.Context, tx *store.Tx, input store.TVMonitoringInput, placementID int64) (*ent.ItemSlot, error) {
	slot, changed, err := tx.SetTVEpisodeMonitoring(ctx, input)
	if err != nil {
		return nil, err
	}
	if slot == nil || !slot.Monitored || slot.TitleSlotID != placementID {
		return nil, problem(409, "conflict", "Episode placement is inconsistent.")
	}
	if !changed {
		return slot, nil
	}
	return slot, tx.Publish(ctx, "tv", "item_slot.monitoring_changed", map[string]any{
		"type": "item_slot.monitoring_changed", "item": strconv.FormatInt(slot.ItemID, 10), "slot": slot.SlotDefinitionID,
		"old": false, "new": true, "cause": "request", "version": slot.Version,
	})
}

// Stamp only after the monitoring effect and decision have succeeded. A
// withdrawn fulfilled request retains its stamp as historical attribution.
func recordRequestFulfilment(ctx context.Context, tx *store.Tx, id int64) error {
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
