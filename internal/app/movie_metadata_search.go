package app

import (
	"errors"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
)

// The fixture harness can assemble App with only the services a call uses.
func (app *App) movieCatalogue() *movie.Catalogue {
	return movie.NewCatalogue(app.store.Catalog, app.managed.LegacyIndexer, app.metadataSources.TMDb(), app.managed.QueueItemSearch, app.clock)
}

func movieProblem(err error) error {
	if p, ok := errors.AsType[*movie.Problem](err); ok {
		return problem(p.Status, p.Code, p.Detail)
	}
	return httpapi.AccessProblem(err)
}

func (app *App) movieAPI() *httpapi.MovieAPI {
	return httpapi.NewMovieAPI(
		func() *ent.Client { return app.store.Catalog },
		func() httpapi.MovieCatalogue { return app.movieCatalogue() },
		func() httpapi.MovieSearch { return app.movieSearch() },
		Slot, movieProblem,
	)
}
