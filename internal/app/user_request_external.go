package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvresolve"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// externalRequestTarget is a discovery result named by provider id
// (RequestExternalTarget). Creation turns it into a catalog target first.
type externalRequestTarget struct {
	Provider      string
	ID            string
	MediaKind     string
	SeasonNumbers []int
}

// resolvedExternalTarget is a provider target after its provider lookups:
// a movie to put in the catalog, or an ingested TVDB series.
type resolvedExternalTarget struct {
	movie    *store.MovieInput
	seriesID int64
	seasons  []int
}

// resolveExternalRequest runs the provider lookups of a provider target before
// the creation transaction. The caller must hold request:create for the kind;
// an exclusion on the provider id refuses the request before any lookup.
//
// A TMDb series is resolved to TVDB (MET-103). When TMDb maps to several TVDB
// series nothing is stored, and 409 metadata_selection_required lists them so
// that the requester can send the chosen tvdb id (DOM-072: an unresolved
// mapping never reaches approval).
func (app *App) resolveExternalRequest(ctx context.Context, p access.Principal, target externalRequestTarget) (*resolvedExternalTarget, error) {
	if err := httpapi.AuthorizeRequestHandoff(p, target.MediaKind); err != nil {
		return nil, err
	}
	// TMDb ids use TMDb's type names; TVDB series use "series".
	namespace := "series"
	switch {
	case target.MediaKind == access.KindMovie:
		namespace = "movie"
	case target.Provider == "tmdb":
		namespace = "tv"
	}
	if err := app.refuseExcludedRef(ctx, target.Provider, namespace, target.ID); err != nil {
		return nil, err
	}
	if target.MediaKind == access.KindMovie {
		if target.Provider != "tmdb" || len(target.SeasonNumbers) != 0 {
			return nil, problem(http.StatusUnprocessableEntity, "validation_failed", "Choose a TMDb movie.")
		}
		movie, err := app.lookupMovie(ctx, "tmdb:"+target.ID)
		if err != nil {
			return nil, err
		}
		return &resolvedExternalTarget{movie: &store.MovieInput{Title: movie.Title, Year: movie.Year, RuntimeMinutes: movie.RuntimeMinutes,
			ExternalIDs: append([]string{"tmdb:" + target.ID}, movie.ExternalIDs...)}}, nil
	}
	ref := metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: target.ID}
	var imdbID string
	var tmdbID int64
	if target.Provider == "tmdb" {
		tmdbID, _ = strconv.ParseInt(target.ID, 10, 64)
		resolved, err := tvresolve.Resolve(ctx, app.tmdb, app.tvdb, metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: target.ID})
		if selection, ok := errors.AsType[*tvresolve.SelectionRequired](err); ok {
			candidates := make([]gen.TVMetadataCandidate, 0, len(selection.Candidates))
			for _, match := range selection.Candidates {
				name := strings.TrimSpace(match.Name)
				if name == "" {
					name = "TVDB series " + match.Ref.ID
				}
				candidates = append(candidates, gen.TVMetadataCandidate{MetadataId: "tvdb:" + match.Ref.ID, Title: name})
			}
			return nil, &httpapi.Problem{Status: http.StatusConflict, Code: "metadata_selection_required",
				Detail: "This TMDb series matches several TVDB series. Request the chosen TVDB series.", Candidates: candidates}
		}
		if err != nil {
			return nil, tvProviderProblem(err)
		}
		ref, imdbID = resolved.Ref, resolved.IMDbID
		if err := app.refuseExcludedRef(ctx, "tvdb", "series", ref.ID); err != nil {
			return nil, err
		}
	}
	snapshot, err := app.tvAssembler.Assemble(ctx, ref)
	if err != nil {
		return nil, tvProviderProblem(err)
	}
	snapshot.Series.IMDbID = imdbID
	series, _, err := tvassemble.Ingest(ctx, app.store, snapshot)
	if errors.Is(err, store.ErrTVCatalogDiffers) {
		return nil, problem(http.StatusConflict, "conflict", "This series already exists with different catalog metadata.")
	}
	if err != nil {
		return nil, err
	}
	if tvdbID, err := strconv.ParseInt(ref.ID, 10, 64); err == nil {
		app.projectSceneMappings(ctx, tvdbID) // MET-030
	}
	app.trackTVSeries(ctx, series.ID, snapshot, tmdbID) // TMDb id, anime ids, refresh root
	return &resolvedExternalTarget{seriesID: series.ID, seasons: target.SeasonNumbers}, nil
}

func (app *App) refuseExcludedRef(ctx context.Context, provider, namespace, value string) error {
	var excluded bool
	err := app.store.Transact(ctx, func(tx *store.Tx) (err error) {
		excluded, err = repo.RequestExcludedRef(ctx, tx, provider, namespace, value)
		return err
	})
	if err == nil && excluded {
		err = requestExcludedProblem()
	}
	return err
}

func requestExcludedProblem() error {
	return problem(http.StatusConflict, "request_excluded", "This title is excluded from requests.")
}

// apply sets the catalog target of scope inside the creation transaction.
func (r *resolvedExternalTarget) apply(ctx context.Context, tx *store.Tx, scope *request.Scope) error {
	if r.movie != nil {
		id, err := store.EnsureRequestedMovieItem(ctx, tx, *r.movie)
		scope.ItemID = id
		return err
	}
	scope.EntityID = r.seriesID
	for _, number := range r.seasons {
		season, err := tx.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(r.seriesID),
			entity.NumberEQ(number)).Only(ctx)
		if err != nil {
			return problem(http.StatusUnprocessableEntity, "validation_failed", "The series has no season "+strconv.Itoa(number)+".")
		}
		scope.ChildEntityIDs = append(scope.ChildEntityIDs, season.ID)
	}
	return nil
}

// isMovieRequest reports a request for a movie item.
func isMovieRequest(row *ent.Intent) bool {
	return row.ItemID != nil && row.Edges.SlotDefinition != nil && row.Edges.SlotDefinition.MediaKind == slotdefinition.MediaKindMovie
}

// approvedMovieRoot is the root that fulfilment of a movie request may use:
// the movie's TitleSlot root in the slot, else the default movie root.
func approvedMovieRoot(ctx context.Context, tx *store.Tx, row *ent.Intent) (string, error) {
	plan, err := store.PlanRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID)
	if err != nil {
		return "", movieFulfilmentProblem(err)
	}
	return plan.RootFolderID, nil
}

func movieFulfilmentProblem(err error) error {
	switch {
	case errors.Is(err, store.ErrRequestedMovieNotComplete):
		return problem(409, "conflict", "The movie is not complete in the catalog.")
	case errors.Is(err, store.ErrMovieHasNoSlot):
		return blockFulfilment(gen.RequestFulfilmentReasonPlacementInvalid, "The movie placement needs a default movie root folder and a movie quality profile.")
	}
	return err
}

// fulfilRequestedMovie places and monitors a requested movie in root only, and
// queues its search when the request asks for one (DOM-068). A deferred error
// means that nothing was written.
func (app *App) fulfilRequestedMovie(ctx context.Context, tx *store.Tx, row *ent.Intent, root string) error {
	plan, err := store.PlanRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID)
	if err != nil {
		return movieFulfilmentProblem(err)
	}
	if plan.RootFolderID != root {
		return &blockedFulfilment{&httpapi.Problem{Status: 404, Code: "not_found", Detail: "Not found."}, gen.RequestFulfilmentReasonPlacementChanged}
	}
	if plan.Paused {
		return blockFulfilment(gen.RequestFulfilmentReasonPlacementPaused, "The movie placement is paused.")
	}
	folder, err := tx.Catalog.RootFolder.Get(ctx, root)
	if err != nil {
		return err
	}
	if issue, _ := inspectRoot(folder); issue != "" {
		return deferFulfilment(gen.RequestFulfilmentReasonStorageUnavailable, "The movie root is unavailable.")
	}
	slot, changed, err := store.EnsureRequestedMovie(ctx, tx, *row.ItemID, row.SlotDefinitionID, plan)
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
	if !row.SearchOnFulfil {
		return nil
	}
	searchID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	if err := tx.Catalog.Search.Create().SetID(searchID.String()).SetItemID(slot.ItemID).Exec(ctx); err != nil {
		return err
	}
	_, err = app.enqueue(ctx, tx, workArgs{Action: "search", ItemID: slot.ItemID, Target: searchID.String(), Owner: app.server.OwnerName, Requester: requesterOf(row)}, 0)
	return err
}

// fulfilApprovedRequest fulfils an approved movie, series or season request
// in the root its approver was authorized for.
func (app *App) fulfilApprovedRequest(ctx context.Context, tx *store.Tx, row *ent.Intent, root string) error {
	if isMovieRequest(row) {
		return app.fulfilRequestedMovie(ctx, tx, row, root)
	}
	return app.fulfilRequestedTVScope(ctx, tx, row, root)
}
