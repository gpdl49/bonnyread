package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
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

// projectSceneMappings projects mappings for one series after it is added.
// A failure is logged: the hourly follow job projects again.
func (app *App) projectSceneMappings(ctx context.Context, tvdbID int64) {
	err := app.store.Transact(ctx, func(tx *store.Tx) error { return mappings.Project(ctx, tx.Catalog, tvdbID) })
	if err != nil {
		slog.WarnContext(ctx, "scene mapping projection failed", "tvdb", tvdbID, "error", err)
	}
}

func (app *App) tvRefresher() *refresh.TV {
	return &refresh.TV{Store: app.store, Assembler: app.metadataSources.Assembler(), TMDb: app.metadataSources.TMDb(), Now: app.clock}
}

// trackTVSeries records metadata and the refresh root after adding a series.
// A failure is logged so the planner can try again.
func (app *App) trackTVSeries(ctx context.Context, seriesID int64, snapshot tvassemble.Snapshot, tmdbID int64) {
	if err := app.tvRefresher().Track(metadata.WithLane(ctx, metadata.LaneAdd), seriesID, snapshot, tmdbID); err != nil {
		slog.WarnContext(ctx, "could not record metadata for a new series", "series", seriesID, "error", err)
	}
}

func (app *App) applyTVMetadataRoot(ctx context.Context, root *ent.MetadataRefresh) (refresh.Result, error) {
	return app.tvRefresher().Refresh(ctx, root, func(ctx context.Context, snapshot tvassemble.Snapshot, at time.Time) (*ent.Entity, error) {
		return tvassemble.Refresh(ctx, app.store, snapshot, at)
	})
}
