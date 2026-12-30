package app

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvresolve"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
)

// externalRequestTarget is a discovery result named by provider id
// (RequestExternalTarget). Creation turns it into a catalog target first.
type resolvedExternalTarget struct {
	movie    *moviecatalog.MovieInput
	seriesID int64
	seasons  []int
}

// R8d composes the kind-specific external target lookups.
// resolveExternalRequest runs the provider lookups of a provider target before
// the creation transaction. The caller must hold request:create for the kind;
// an exclusion on the provider id refuses the request before any lookup.
//
// A TMDb series is resolved to TVDB (MET-103). When TMDb maps to several TVDB
// series nothing is stored, and 409 metadata_selection_required lists them so
// that the requester can send the chosen tvdb id (DOM-072: an unresolved
// mapping never reaches approval).
func (app *App) lookupRequestTarget(ctx context.Context, target request.ExternalTarget, checkReference request.CheckExternalReference) (*resolvedExternalTarget, error) {
	// TMDb ids use TMDb's type names; TVDB series use "series".
	namespace := "series"
	switch {
	case target.MediaKind == access.KindMovie:
		namespace = "movie"
	case target.Provider == "tmdb":
		namespace = "tv"
	}
	if err := checkReference(ctx, target.Provider, namespace, target.ID); err != nil {
		return nil, err
	}
	if target.MediaKind == access.KindMovie {
		input, err := app.movieCatalogue().ResolveRequestTarget(ctx, target)
		if err != nil {
			return nil, movieProblem(err)
		}
		return &resolvedExternalTarget{movie: input}, nil
	}
	ref := metadata.Ref{Source: tvdb.SourceID, Kind: metadata.Series, ID: target.ID}
	var imdbID string
	var tmdbID int64
	if target.Provider == "tmdb" {
		tmdbID, _ = strconv.ParseInt(target.ID, 10, 64)
		resolved, err := tvresolve.Resolve(ctx, app.metadataSources.TMDb(), app.metadataSources.TVDB(), metadata.Ref{Source: tmdb.SourceID, Kind: metadata.Series, ID: target.ID})
		if selection, ok := errors.AsType[*tvresolve.SelectionRequired](err); ok {
			candidates := make([]request.MetadataCandidate, 0, len(selection.Candidates))
			for _, match := range selection.Candidates {
				name := strings.TrimSpace(match.Name)
				if name == "" {
					name = "TVDB series " + match.Ref.ID
				}
				candidates = append(candidates, request.MetadataCandidate{MetadataId: "tvdb:" + match.Ref.ID, Title: name})
			}
			return nil, &request.MetadataSelection{
				Detail: "This TMDb series matches several TVDB series. Request the chosen TVDB series.", Candidates: candidates}
		}
		if err != nil {
			return nil, tvProviderProblem(err)
		}
		ref, imdbID = resolved.Ref, resolved.IMDbID
		if err := checkReference(ctx, "tvdb", "series", ref.ID); err != nil {
			return nil, err
		}
	}
	snapshot, err := app.metadataSources.Assembler().Assemble(ctx, ref)
	if err != nil {
		return nil, tvProviderProblem(err)
	}
	snapshot.Series.IMDbID = imdbID
	series, _, err := tvassemble.Ingest(ctx, snapshot, func(ctx context.Context, input model.TVCatalogSeries) (*ent.Entity, bool, error) {
		return tvcatalog.IngestTVSeries(ctx, app.store, input)
	})
	if errors.Is(err, tvcatalog.ErrTVCatalogDiffers) {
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

func (r *resolvedExternalTarget) apply(ctx context.Context, tx *store.Tx, scope *request.Scope) error {
	if r.movie != nil {
		id, err := moviecatalog.EnsureRequestedMovieItem(ctx, tx, *r.movie)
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

// R8d composes the kind-specific fulfiller with the request service.
// fulfilApprovedRequest fulfils an approved movie, series or season request
// in the root its approver was authorized for.
func (app *App) applyApprovedRequest(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) error {
	row, root := scope.Intent, scope.Root
	if repo.IsMovie(row) {
		return app.movieSearch().FulfilRequestedMovie(ctx, tx, row, root)
	}
	return app.fulfilRequestedTVScope(ctx, tx, row, root)
}

func (app *App) resolveRequestTarget(ctx context.Context, target request.ExternalTarget, checkReference request.CheckExternalReference) (request.ConfirmTarget, error) {
	resolved, err := app.lookupRequestTarget(ctx, target, checkReference)
	if err != nil {
		return nil, err
	}
	return resolved.apply, nil
}
