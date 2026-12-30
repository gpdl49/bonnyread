package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/settingspreview"
)

var _ httpapi.NamingBackend = (*App)(nil)

func (app *App) namingService() *namingsvc.Service {
	movies := movie.NewNaming(func() releaseparser.Engine { return app.releaseParser })
	return namingsvc.New(app.store, app.rootMu.RLocker(), &app.rootMu, namingsvc.Hooks{
		RenameScope: renameScope, SuppressWatch: app.SuppressWatch, DownloadDir: app.downloadDir,
	}, movies, tv.Naming{})
}

func (app *App) ListNamingSchemes(ctx context.Context, kind string) (gen.NamingSchemes, error) {
	result, err := app.namingService().ListNamingSchemes(ctx, kind)
	return httpapi.NamingSchemesToWire(result), httpapi.NamingProblem(err)
}

func (app *App) GetNamingScheme(ctx context.Context, id string) (gen.NamingScheme, error) {
	result, err := app.namingService().GetNamingScheme(ctx, id)
	return httpapi.NamingSchemeToWire(result), httpapi.NamingProblem(err)
}

func (app *App) CreateNamingScheme(ctx context.Context, input gen.NamingSchemeInput) (gen.NamingScheme, error) {
	result, err := app.namingService().CreateScheme(ctx, httpapi.NamingSchemeInputFromWire(input), nil)
	return httpapi.NamingSchemeToWire(result), httpapi.NamingProblem(err)
}

func (app *App) ReplaceNamingScheme(ctx context.Context, id, ifMatch string, input gen.NamingSchemeInput) (gen.NamingScheme, error) {
	result, err := app.namingService().ReplaceNamingScheme(ctx, id, ifMatch, httpapi.NamingSchemeInputFromWire(input))
	return httpapi.NamingSchemeToWire(result), httpapi.NamingProblem(err)
}

func (app *App) DeleteNamingScheme(ctx context.Context, id string) error {
	return httpapi.NamingProblem(app.namingService().DeleteNamingScheme(ctx, id))
}

func (app *App) GetNamingAssignment(ctx context.Context, kind string) (gen.NamingAssignment, error) {
	result, err := app.namingService().GetNamingAssignment(ctx, kind)
	return httpapi.NamingAssignmentToWire(result), httpapi.NamingProblem(err)
}

func (app *App) SetNamingAssignment(ctx context.Context, kind string, input gen.NamingAssignmentInput) (gen.NamingAssignment, error) {
	result, err := app.namingService().SetNamingAssignment(ctx, kind, namingsvc.NamingAssignmentInput(input))
	return httpapi.NamingAssignmentToWire(result), httpapi.NamingProblem(err)
}

func (app *App) PreviewNaming(ctx context.Context, input gen.NamingPreviewRequest) (gen.NamingPreview, error) {
	result, err := app.namingService().PreviewNaming(ctx, httpapi.NamingPreviewRequestFromWire(input))
	return httpapi.NamingPreviewToWire(result), httpapi.NamingProblem(err)
}

func (app *App) GetRenamePlan(ctx context.Context) (gen.RenamePlan, error) {
	result, err := app.namingService().GetRenamePlan(ctx)
	return httpapi.RenamePlanToWire(result), httpapi.NamingProblem(err)
}

func (app *App) ApplyRenamePlan(ctx context.Context, input gen.RenamePlanApplyRequest) (gen.RenamePlanApplyResult, error) {
	result, err := app.namingService().ApplyRenamePlan(ctx, namingsvc.RenamePlanApplyRequest(input))
	return httpapi.RenamePlanApplyResultToWire(result), httpapi.NamingProblem(err)
}

func (app *App) CreateNamingSchemeFromSettingsPreview(ctx context.Context, input gen.NamingSchemeFromPreview) (gen.NamingSchemeImport, error) {
	ctx, cancel := callContext(ctx)
	defer cancel()
	var load func(context.Context) (settingspreview.RadarrNaming, error)
	if client := app.settingsPreview[settingspreview.Radarr]; client != nil {
		load = client.PreviewRadarrNaming
	}
	result, err := app.namingService().CreateNamingSchemeFromSettingsPreview(ctx, namingsvc.NamingSchemeFromPreview(input), load)
	return httpapi.NamingSchemeImportToWire(result), httpapi.NamingProblem(err)
}
