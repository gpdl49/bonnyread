package movie

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/library/movieavailability"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	requestmodel "github.com/gpdl49/bonnyread/internal/domain/request/model"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
)

// ApprovedRequestRoot is the root that fulfilment of a movie request may use:
// the movie's TitleSlot root in the slot, else the default movie root.
func ApprovedRequestRoot(ctx context.Context, tx *store.Tx, row *ent.Intent) (string, error) {
	plan, err := moviecatalog.PlanRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID)
	if err != nil {
		return "", fulfilmentProblem(err)
	}
	return plan.RootFolderID, nil
}

func fulfilmentProblem(err error) error {
	switch {
	case errors.Is(err, moviecatalog.ErrRequestedMovieNotComplete):
		return requestmodel.Problem(409, "conflict", "The movie is not complete in the catalog.")
	case errors.Is(err, moviecatalog.ErrMovieHasNoSlot):
		return requestmodel.BlockFulfilment(requestmodel.RequestFulfilmentReasonPlacementInvalid, "The movie placement needs a default movie root folder and a movie quality profile.")
	}
	return err
}

// fulfilRequestedMovie places and monitors a requested movie in root only, and
// queues its search when the request asks for one (DOM-068). A deferred error
// means that nothing was written.
func (s *Search) FulfilRequestedMovie(ctx context.Context, tx *store.Tx, row *ent.Intent, root string) error {
	plan, err := moviecatalog.PlanRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID)
	if err != nil {
		return fulfilmentProblem(err)
	}
	if plan.RootFolderID != root {
		return &requestmodel.BlockedFulfilment{Denial: requestmodel.Problem(404, "not_found", "Not found."), Reason: requestmodel.RequestFulfilmentReasonPlacementChanged}
	}
	if plan.Paused {
		return requestmodel.BlockFulfilment(requestmodel.RequestFulfilmentReasonPlacementPaused, "The movie placement is paused.")
	}
	folder, err := tx.Catalog.RootFolder.Get(ctx, root)
	if err != nil {
		return err
	}
	if issue, _ := libraryroots.InspectRoot(folder, s.availableBytes); issue != "" {
		return requestmodel.DeferFulfilment(requestmodel.RequestFulfilmentReasonStorageUnavailable, "The movie root is unavailable.")
	}
	slot, changed, err := moviecatalog.EnsureRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID, plan, s.clock())
	if err != nil {
		return err
	}
	if changed {
		if err := tx.Publish(ctx, "items", "item_slot.monitoring_changed", map[string]any{
			"type": "item_slot.monitoring_changed", "item": strconv.FormatInt(slot.ItemID, 10), "slot": slot.SlotDefinitionID,
			"old": false, "new": true, "cause": "request", "version": slot.Version,
		}); err != nil {
			return err
		}
	}
	if !row.SearchOnFulfil || slot.SearchHold {
		return nil
	}
	availability, err := movieavailability.ForItem(ctx, tx.Catalog, slot.ItemID, slot.TitleSlotID, s.clock())
	if err != nil {
		return err
	}
	if !availability.Available {
		_, err = s.managed.QueueItemSearch(ctx, tx, slot.ItemID, searchintent.LaneAdded, "request_fulfilled", row.RequestedBy)
		return err
	}
	searchID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	if err := tx.Catalog.Search.Create().SetID(searchID.String()).SetItemID(slot.ItemID).Exec(ctx); err != nil {
		return err
	}
	_, err = s.enqueue(ctx, tx, workflow.Args{Action: "search", ItemID: slot.ItemID, Target: searchID.String(), Owner: s.owner(), Requester: repo.RequesterOf(row)}, 0)
	return err
}

// CheckRequestSupport accepts a complete movie that is not yet monitored
// in the slot.
func CheckRequestSupport(ctx context.Context, tx *store.Tx, scope requestmodel.Scope, body requestmodel.AdmissionChoices) error {
	if body.Preset != nil || (body.IncludeSpecials != nil && *body.IncludeSpecials) {
		return requestmodel.Problem(422, "validation_failed", "A movie request takes no preset or includeSpecials.")
	}
	plan, err := moviecatalog.PlanRequestedMovie(ctx, tx, scope.ItemID, scope.SlotID)
	switch {
	case errors.Is(err, moviecatalog.ErrRequestedMovieNotComplete):
		return requestmodel.Problem(409, "conflict", "The movie is not complete in the catalog.")
	case errors.Is(err, moviecatalog.ErrMovieHasNoSlot):
		return requestmodel.Problem(409, "conflict", "Configure a default movie root folder and a movie quality profile before requesting movies.")
	case err != nil:
		return err
	case plan.Monitored:
		return requestmodel.Problem(409, "already_in_library", "This movie is already monitored in this slot.")
	}
	return nil
}

func CheckRequestRetry(ctx context.Context, tx *store.Tx, scope requestmodel.FulfilmentScope, availableBytes func(*os.Root) (*int64, error)) (requestmodel.RequestFulfilmentReason, error) {
	row := scope.Intent
	reason := requestmodel.RequestFulfilmentReasonQueued
	plan, err := moviecatalog.PlanRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID)
	switch {
	case err != nil:
		return "", fulfilmentProblem(err)
	case plan.RootFolderID != scope.Root:
		return "", requestmodel.BlockFulfilment(requestmodel.RequestFulfilmentReasonPlacementChanged, "The movie is no longer in the library root that this request was approved for.")
	case plan.Paused:
		return "", requestmodel.BlockFulfilment(requestmodel.RequestFulfilmentReasonPlacementPaused, "The movie placement is paused.")
	}
	folder, err := tx.Catalog.RootFolder.Get(ctx, plan.RootFolderID)
	if err != nil {
		return "", err
	}
	if issue, _ := libraryroots.InspectRoot(folder, availableBytes); issue != "" {
		reason = requestmodel.RequestFulfilmentReasonStorageUnavailable
	}
	return reason, nil
}

func (s *Catalogue) ResolveRequestTarget(ctx context.Context, target requestmodel.ExternalTarget) (*moviecatalog.MovieInput, error) {
	if target.Provider != "tmdb" || len(target.SeasonNumbers) != 0 {
		return nil, problem(http.StatusUnprocessableEntity, "validation_failed", "Choose a TMDb movie.")
	}
	movie, err := s.Lookup(ctx, "tmdb:"+target.ID)
	if err != nil {
		return nil, err
	}
	return &moviecatalog.MovieInput{Title: movie.Title, Year: movie.Year, RuntimeMinutes: movie.RuntimeMinutes,
		ExternalIDs: append([]string{"tmdb:" + target.ID}, movie.ExternalIDs...)}, nil
}
