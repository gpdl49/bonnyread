package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/movie"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

func (app *App) includedKinds() (*movie.Module, *tv.Module) {
	return app.movieModule(), app.tvModule()
}

func (app *App) movieModule() *movie.Module {
	return movie.NewModule(app.movieSearch(), app.movieAttempt, app.seed, app.writeFileMetadata)
}

func (app *App) tvModule() *tv.Module {
	return tv.NewModule(app.store, app.tvPacks, app.tvSearch, app.tvAttempt, app.seed)
}

func (app *App) workflowWorker(movie *movie.Module, tv *tv.Module) *workflow.Worker {
	return workflow.NewWorker(app.store, app.nodeID, moviecatalog.ReindexTitle,
		workflow.ComposeActions(movie.Actions(), tv.Actions()))
}
