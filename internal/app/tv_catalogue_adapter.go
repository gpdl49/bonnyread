package app

import "github.com/gpdl49/bonnyread/internal/kinds/tv"

// R8d owns composition. Resolve the current source clients for directly
// constructed Apps as well as those assembled by Open.
func (app *App) tvCatalogue() *tv.Catalogue {
	sources := app.metadataSources
	return tv.NewCatalogue(app.store, sources.TMDb(), sources.TVDB(), sources.Assembler(), app.clock)
}
