package app

import (
	"context"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/domain/request/repo"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// externalRequestTarget is a discovery result named by provider id
// (RequestExternalTarget). Creation turns it into a catalog target first.
type resolvedExternalTarget struct {
	movie  *moviecatalog.MovieInput
	series *tv.ResolvedRequestTarget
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
	series, err := app.tvCatalogue().ResolveRequestTarget(ctx, target, checkReference)
	if err != nil {
		return nil, tvProblem(err)
	}
	return &resolvedExternalTarget{series: series}, nil
}

func (r *resolvedExternalTarget) apply(ctx context.Context, tx *store.Tx, scope *request.Scope) error {
	if r.movie != nil {
		id, err := moviecatalog.EnsureRequestedMovieItem(ctx, tx, *r.movie)
		scope.ItemID = id
		return err
	}
	return tvProblem(r.series.Apply(ctx, tx, scope))
}

// R8d composes the kind-specific fulfiller with the request service.
// fulfilApprovedRequest fulfils an approved movie, series or season request
// in the root its approver was authorized for.
func (app *App) applyApprovedRequest(ctx context.Context, tx *store.Tx, scope request.FulfilmentScope) error {
	row, root := scope.Intent, scope.Root
	if repo.IsMovie(row) {
		return app.movieSearch().FulfilRequestedMovie(ctx, tx, row, root)
	}
	return tvProblem(app.tvSearch().FulfilRequestedScope(ctx, tx, row, root))
}

func (app *App) resolveRequestTarget(ctx context.Context, target request.ExternalTarget, checkReference request.CheckExternalReference) (request.ConfirmTarget, error) {
	resolved, err := app.lookupRequestTarget(ctx, target, checkReference)
	if err != nil {
		return nil, err
	}
	return resolved.apply, nil
}
