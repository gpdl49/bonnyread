package app

import (
	"context"
	"errors"
	"net/http"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
)

// R8d moves these movie catalogue bindings to composition and the API edge.
// The fixture harness can assemble App with only the services a call uses.
func (app *App) movieCatalogue() *movie.Catalogue {
	return movie.NewCatalogue(app.managed.LegacyIndexer, app.metadataSources.TMDb(), app.managed.QueueItemSearch)
}

func movieProblem(err error) error {
	if p, ok := errors.AsType[*movie.Problem](err); ok {
		return problem(p.Status, p.Code, p.Detail)
	}
	return httpapi.AccessProblem(err)
}

func (app *App) lookupMovie(ctx context.Context, metadataID string) (acquisition.Movie, error) {
	row, err := app.movieCatalogue().Lookup(ctx, metadataID)
	return row, movieProblem(err)
}

func (app *App) searchMovieMetadata(ctx context.Context, query string) (httpapi.Reply, error) {
	rows, err := app.movieCatalogue().SearchMetadata(ctx, requestPrincipal(ctx), query)
	if err != nil {
		return httpapi.Reply{}, movieProblem(err)
	}
	results := make([]gen.MovieMetadataResult, 0, len(rows))
	for _, row := range rows {
		results = append(results, gen.MovieMetadataResult{MetadataId: row.MetadataID, Title: row.Title, Year: row.Year})
	}
	return response(http.StatusOK, gen.MovieMetadataResults{Results: results})
}
