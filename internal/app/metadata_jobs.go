package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

func (app *App) metadataRefreshJobs() *refresh.Jobs {
	sources := app.metadataSources
	return refresh.NewJobs(app.store, sources.TVDB(), sources.TMDb(), sources.Gate, app.clock, tv.NewMetadataRefresh(app.tvCatalogue))
}
