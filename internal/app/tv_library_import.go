package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

var _ httpapi.TVLibraryImportBackend = (*App)(nil)

func (app *App) tvAdoption() *tv.Adoption {
	return tv.NewAdoption(app.tvCatalogue(), app.releaseParser, &app.rootMu,
		func() tv.ScanQueue { return app.scanService() })
}
func (app *App) ListTVLibraryImportProposals(ctx context.Context, rootID string) (gen.TVLibraryImportProposals, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	return httpapi.ListTVLibraryImportProposals(ctx, app.tvAdoption(), rootID, tvProblem)
}

func (app *App) ConfirmTVLibraryImport(ctx context.Context, input gen.TVLibraryImportConfirmation) (gen.TVLibraryImportResult, error) {
	return httpapi.ConfirmTVLibraryImport(ctx, app.tvAdoption(), input, tvProblem)
}
