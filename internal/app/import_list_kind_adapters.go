package app

import (
	librarylists "github.com/gpdl49/bonnyread/internal/domain/library/lists"

	"context"

	"github.com/gpdl49/bonnyread/internal/domain/library"
)

// importListHTTP replaces the outbound client in tests.
var importListHTTP library.HTTPDoer

// importListClient goes through the shared egress. List URLs are configured
// by an admin, so private addresses are allowed.
func (app *App) importListClient(ctx context.Context) (library.HTTPDoer, error) {
	if importListHTTP != nil {
		return importListHTTP, nil
	}
	return librarylists.HTTPClient(ctx, app.store.Catalog)
}

// R8d composes list fulfilment in the caller's transaction.
func (app *App) importListService() *librarylists.Service {
	return librarylists.New(app.store, app.clock, app.importListClient, app.movieSearch().FulfilListMovie, app.tvSearch().FulfilListSeries)
}

func (app *App) SyncImportLists(ctx context.Context, force bool) (librarylists.ImportListSyncReport, error) {
	return app.importListService().SyncImportLists(ctx, force)
}
