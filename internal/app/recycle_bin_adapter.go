package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
)

func (app *App) GetRecycleBinSettings(ctx context.Context) (gen.RecycleBinSettings, error) {
	value, err := importing.ReadRecycleBinSettings(ctx, app.store.Catalog)
	return recycleBinToWire(value), httpapi.ImportProblem(err)
}

func (app *App) ReplaceRecycleBinSettings(ctx context.Context, input gen.RecycleBinSettings) (gen.RecycleBinSettings, error) {
	value := importing.RecycleBinSettings{Path: input.Path, RetentionDays: input.RetentionDays, UnmonitorOnDelete: input.UnmonitorOnDelete}
	for _, row := range input.Roots {
		value.Roots = append(value.Roots, importing.RecycleBinRootSettings{RootID: row.RootId, Path: row.Path, RetentionDays: row.RetentionDays})
	}
	value, err := importing.ReplaceRecycleBinSettings(ctx, app.rootMu.RLocker(), app.auditTransact, app.stateDir, app.downloadDir, value)
	return recycleBinToWire(value), httpapi.ImportProblem(err)
}

func recycleBinToWire(value importing.RecycleBinSettings) gen.RecycleBinSettings {
	body := gen.RecycleBinSettings{Path: value.Path, RetentionDays: value.RetentionDays, UnmonitorOnDelete: value.UnmonitorOnDelete}
	if value.Roots != nil {
		body.Roots = make([]gen.RecycleBinRootSettings, 0, len(value.Roots))
	}
	for _, row := range value.Roots {
		body.Roots = append(body.Roots, gen.RecycleBinRootSettings{RootId: row.RootID, Path: row.Path, RetentionDays: row.RetentionDays})
	}
	return body
}
