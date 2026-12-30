package app

import (
	"context"
	"log/slog"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func (app *App) setupMetadata(ctx context.Context, config Config) (err error) {
	app.metadataSources, err = sources.New(ctx, app.Credentials(), settings.DefaultProxy(app.store.Catalog, settings.Metadata()),
		app.managed.RateLimiter, app.clock, sources.Origins{TVDB: config.TVDBOrigin, TMDb: config.TMDbOrigin}, func() *store.Store { return app.store })
	return err
}

func (app *App) runMetadataHealth(ctx context.Context) {
	if app.observability == nil {
		return
	}
	if err := app.observability.health.RunCheck(ctx, sources.SourceCheckID); err != nil && ctx.Err() == nil {
		slog.WarnContext(ctx, "Metadata source health check failed", "error", err)
	}
}
