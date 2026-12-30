package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"strconv"

	requestpolicy "github.com/gpdl49/bonnyread/internal/domain/request"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/follow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// These movie and TV adapters keep their existing catalog and search actions
// together until R8 moves them to the kind packages.
func (app *App) applyPendingRequest(ctx context.Context, tx *store.Tx, scope requestpolicy.FulfilmentScope) (string, error) {
	row := scope.Intent
	if requestpolicy.IsMovie(row) {
		root, err := approvedMovieRoot(ctx, tx, row)
		if err != nil {
			return "", err
		}
		return root, app.fulfilRequestedMovie(ctx, tx, row, root)
	}
	if row.EntityID == nil {
		return "", fulfilRequestedEpisode(ctx, tx, row)
	}
	seriesID, root, err := approvedRequestRoot(ctx, tx, row)
	if err != nil {
		return "", err
	}
	err = app.fulfilRequestedTVScope(ctx, tx, row, root)
	var waiting *requestpolicy.DeferredFulfilment
	if !errors.As(err, &waiting) {
		return root, err
	}
	// The plan may have stopped before the placement was checked.
	_, err = resolveRequestTVPlacement(ctx, tx, &tvRequestPlan{SeriesID: seriesID, SlotID: row.SlotDefinitionID}, root)
	if err != nil && !errors.As(err, new(*requestpolicy.DeferredFulfilment)) {
		return root, err
	}
	return root, waiting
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
	root, err := requestpolicy.SeriesRoot(ctx, tx, seriesID, row.SlotDefinitionID)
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
		return intent, nil, requestpolicy.NewProblem(409, "conflict", "This request predates stored fulfilment choices. Withdraw it and request again.")
	}
	scope := request.Scope{Kind: row.Edges.SlotDefinition.MediaKind, SlotID: row.SlotDefinitionID, EntityID: *row.EntityID, IncludeSpecials: row.IncludeSpecials}
	for _, child := range row.Edges.Scope {
		scope.ChildEntityIDs = append(scope.ChildEntityIDs, child.EntityID)
	}
	if scope.Kind != "tv" {
		return intent, nil, requestpolicy.NewProblem(409, "conflict", "Only TV requests can be fulfilled.")
	}
	if intent, err = request.New(requestpolicy.RequesterOf(row), scope); err != nil {
		return intent, nil, err
	}
	if plan, err = planTVRequest(ctx, tx, intent, string(*row.Preset), row.SearchOnFulfil); err != nil {
		return intent, nil, err
	}
	if len(plan.Seasons) == 0 {
		return intent, nil, requestpolicy.NewProblem(409, "conflict", "The series has no known seasons to fulfil.")
	}
	return intent, plan, nil
}

func fulfilRequestedEpisode(ctx context.Context, tx *store.Tx, row *ent.Intent) error {
	if row.ItemID == nil || row.SlotDefinitionID != tvMonitoringSlotID || row.Edges.SlotDefinition.MediaKind != "tv" || row.IncludeSpecials || len(row.Edges.Scope) != 0 {
		return requestpolicy.NewProblem(409, "conflict", "This request has no supported episode fulfilment plan.")
	}
	episode, err := tx.Catalog.EpisodeInfo.Query().Where(episodeinfo.IDEQ(*row.ItemID), episodeinfo.UnverifiedSceneEQ(false), episodeinfo.SeasonNumberGT(0), episodeinfo.EpisodeNumberGT(0),
		episodeinfo.HasItemWith(item.KindEQ(item.KindEpisode), item.CatalogStateEQ(item.CatalogStateComplete)),
		episodeinfo.HasSeasonWith(entity.KindEQ(entity.KindSeason), entity.CatalogStateEQ(entity.CatalogStateComplete),
			entity.HasParentWith(entity.KindEQ(entity.KindSeries), entity.CatalogStateEQ(entity.CatalogStateComplete)))).
		WithItem().WithSeason().Only(ctx)
	if ent.IsNotFound(err) {
		return requestpolicy.NewProblem(409, "conflict", "A complete episode with verified standard numbering is required.")
	}
	if err != nil {
		return err
	}
	season := episode.Edges.Season
	if season.ParentID == nil || season.Number == nil || *season.Number != episode.SeasonNumber || episode.Edges.Item.ContainerID == nil || *episode.Edges.Item.ContainerID != season.ID {
		return requestpolicy.NewProblem(409, "conflict", "Episode catalog membership is inconsistent.")
	}
	placement, err := tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(row.SlotDefinitionID), titleslot.MonitoredEQ(true),
		titleslot.HasTitleWith(title.EntityIDEQ(*season.ParentID), title.KindEQ(title.KindSeries), title.MediaKindEQ(title.MediaKindTv), title.SeriesTypeEQ(title.SeriesTypeStandard))).WithRootFolder().Only(ctx)
	if ent.IsNotFound(err) {
		return requestpolicy.NewProblem(409, "conflict", "The standard series needs an existing monitored placement for this slot.")
	}
	if err != nil {
		return err
	}
	input := store.TVMonitoringInput{EpisodeID: episode.ID, SeriesID: *season.ParentID, Monitored: true, SlotDefinitionID: row.SlotDefinitionID,
		RootFolderID: placement.RootFolderID, QualityProfileID: placement.QualityProfileID, Path: placement.Path}
	if issue, _ := inspectRoot(placement.Edges.RootFolder); issue != "" {
		return requestpolicy.NewProblem(409, "conflict", "The series root is unavailable.")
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
		return nil, requestpolicy.NewProblem(409, "conflict", "Episode placement is inconsistent.")
	}
	if !changed {
		return slot, nil
	}
	return slot, tx.Publish(ctx, "tv", "item_slot.monitoring_changed", map[string]any{
		"type": "item_slot.monitoring_changed", "item": strconv.FormatInt(slot.ItemID, 10), "slot": slot.SlotDefinitionID,
		"old": false, "new": true, "cause": "request", "version": slot.Version,
	})
}

// checkRequestRetry reads whether a job could fulfil the request now or by
// waiting, and returns the reason to report until it runs. It refuses what only
// a change to the library or catalog resolves. The job checks everything again.
func checkRequestRetry(ctx context.Context, tx *store.Tx, scope requestpolicy.FulfilmentScope) (requestpolicy.RequestFulfilmentReason, error) {
	row := scope.Intent
	reason := requestpolicy.RequestFulfilmentReasonQueued
	var waiting *requestpolicy.DeferredFulfilment
	if requestpolicy.IsMovie(row) {
		plan, err := store.PlanRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID)
		switch {
		case err != nil:
			return "", movieFulfilmentProblem(err)
		case plan.RootFolderID != scope.Root:
			return "", requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonPlacementChanged, "The movie is no longer in the library root that this request was approved for.")
		case plan.Paused:
			return "", requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonPlacementPaused, "The movie placement is paused.")
		}
		folder, err := tx.Catalog.RootFolder.Get(ctx, plan.RootFolderID)
		if err != nil {
			return "", err
		}
		if issue, _ := inspectRoot(folder); issue != "" {
			reason = requestpolicy.RequestFulfilmentReasonStorageUnavailable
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
		reason, plan, err = waiting.Reason, &tvRequestPlan{SeriesID: requestSeriesID(target), SlotID: row.SlotDefinitionID}, nil
	}
	if err != nil {
		return "", requestpolicy.FulfilmentProblem(err)
	}
	_, err = resolveRequestTVPlacement(ctx, tx, plan, scope.Root)
	var blocked *requestpolicy.BlockedFulfilment
	switch {
	case errors.As(err, &waiting):
		reason = waiting.Reason
	case errors.As(err, &blocked) && blocked.Reason == requestpolicy.RequestFulfilmentReasonPlacementChanged:
		return "", requestpolicy.BlockFulfilment(requestpolicy.RequestFulfilmentReasonPlacementChanged, "The series is no longer in the library root that this request was approved for.")
	case err != nil:
		return "", requestpolicy.FulfilmentProblem(err)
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
		return "", requestpolicy.FulfilmentProblem(store.ErrTVFollowConflict)
	}
	return reason, nil
}
func checkRequestSupport(ctx context.Context, tx *store.Tx, requester string, scope request.Scope, body requestpolicy.CreateUserRequest) error {
	if scope.Kind == slotdefinition.MediaKindMovie && scope.ItemID != 0 {
		return checkMovieRequestSupport(ctx, tx, scope, body)
	}
	if scope.Kind != slotdefinition.MediaKindTv || scope.EntityID == 0 {
		return requestpolicy.NewProblem(422, "validation_failed", "Only movies, TV series and seasons can be requested.")
	}
	if body.Preset == nil || *body.Preset != requestpolicy.RequestPresetAll {
		return requestpolicy.NewProblem(422, "validation_failed", "State the preset. Only all is supported.")
	}
	if body.SearchOnFulfil == nil {
		return requestpolicy.NewProblem(422, "validation_failed", "State searchOnFulfil.")
	}
	intent, err := request.New(requester, scope)
	if err != nil {
		return requestpolicy.NewProblem(422, "validation_failed", "The request scope is invalid.")
	}
	plan, err := planTVRequest(ctx, tx, intent, string(*body.Preset), *body.SearchOnFulfil)
	if err != nil {
		return err
	}
	if len(plan.Seasons) == 0 {
		return requestpolicy.NewProblem(409, "conflict", "The series has no known seasons to request.")
	}
	return nil
}

// checkMovieRequestSupport accepts a complete movie that is not yet monitored
// in the slot.
func checkMovieRequestSupport(ctx context.Context, tx *store.Tx, scope request.Scope, body requestpolicy.CreateUserRequest) error {
	if body.Preset != nil || (body.IncludeSpecials != nil && *body.IncludeSpecials) {
		return requestpolicy.NewProblem(422, "validation_failed", "A movie request takes no preset or includeSpecials.")
	}
	plan, err := store.PlanRequestedMovie(ctx, tx, scope.ItemID, scope.SlotID)
	switch {
	case errors.Is(err, store.ErrRequestedMovieNotComplete):
		return requestpolicy.NewProblem(409, "conflict", "The movie is not complete in the catalog.")
	case errors.Is(err, store.ErrMovieHasNoSlot):
		return requestpolicy.NewProblem(409, "conflict", "Configure a default movie root folder and a movie quality profile before requesting movies.")
	case err != nil:
		return err
	case plan.Monitored:
		return requestpolicy.NewProblem(409, "already_in_library", "This movie is already monitored in this slot.")
	}
	return nil
}
