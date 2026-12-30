package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
)

func (app *App) ListProfileDatabases(ctx context.Context, params gen.ListProfileDatabasesParams) (gen.ProfileDatabasePage, error) {
	return httpapi.ListProfileDatabases(ctx, app.pcdRepository(), params)
}

func (app *App) ListProfileDatabaseEntities(ctx context.Context, databaseID int64, params gen.ListProfileDatabaseEntitiesParams) (gen.ProfileEntitySummaryPage, error) {
	return httpapi.ListProfileDatabaseEntities(ctx, app.pcdRepository(), databaseID, params)
}

func (app *App) ListProfileDatabaseConflicts(ctx context.Context, databaseID int64, params gen.ListProfileDatabaseConflictsParams) (gen.ProfileConflictPage, error) {
	return httpapi.ListProfileDatabaseConflicts(ctx, app.pcdRepository(), databaseID, params)
}
