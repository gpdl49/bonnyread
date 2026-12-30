package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// Resolve the current source clients for directly
// constructed Apps as well as those assembled by Open.
func (app *App) tvCatalogue() *tv.Catalogue {
	sources := app.metadataSources
	return tv.NewCatalogue(app.store, sources.TMDb(), sources.TVDB(), sources.Assembler(), app.clock, app.tvSearch().WakeFold)
}
func (app *App) tvAPI() *httpapi.TVAPI {
	return httpapi.NewTVAPI(func() httpapi.TVCatalogue { return app.tvCatalogue() }, func() httpapi.TVSearch { return app.tvSearch() }, tvProblem,
		func(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
			return app.metadataRefreshJobs().Run(ctx, root)
		}, requestRootIssue, func(ctx context.Context, tx *store.Tx, ids ...int64) error {
			return app.tvSearch().ResolveItemSlotHolds(ctx, tx, ids...)
		})
}
