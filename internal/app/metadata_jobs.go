package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

func (app *App) metadataRefreshJobs() *refresh.Jobs {
	sources := app.metadataSources
	jobs := refresh.NewJobs(app.store, sources.TVDB(), sources.TMDb(), sources.Gate, app.clock, tv.NewMetadataRefresh(app.tvCatalogue))
	jobs.Movie = movie.MetadataRefresh{Store: app.store, Source: sources.TMDb(), Now: app.clock, WakeAvailability: app.movieSearch().WakeAvailability}
	jobs.Credentials = sources
	return jobs
}
