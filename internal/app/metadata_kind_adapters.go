package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// R8 moves these catalogue callbacks with the TV workflows.
func projectAllSceneMappings(ctx context.Context, tx *store.Tx) error {
	return mappings.Project(ctx, tx.Catalog)
}

// R8d binds the metadata refresh callback at composition.
func (app *App) applyTVMetadataRoot(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
	return app.tvCatalogue().ApplyMetadataRoot(ctx, root)
}

func (app *App) projectSceneMappings(ctx context.Context, tvdbID int64) {
	app.tvCatalogue().ProjectSceneMappings(ctx, tvdbID)
}

func (app *App) trackTVSeries(ctx context.Context, seriesID int64, snapshot tvassemble.Snapshot, tmdbID int64) {
	app.tvCatalogue().TrackSeries(ctx, seriesID, snapshot, tmdbID)
}
