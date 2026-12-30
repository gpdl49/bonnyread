package app

import (
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"

	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

var _ httpapi.IndexerBackend = (*App)(nil)

func (app *App) ListIndexers(ctx context.Context, params gen.ListIndexersParams) (gen.IndexerList, error) {
	return httpapi.ListManagedIndexers(ctx, app.store.Catalog, params)
}

func (app *App) GetIndexer(ctx context.Context, id string) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.GetIndexer(ctx, id))
}

func (app *App) CreateIndexer(ctx context.Context, in gen.IndexerCreate) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.CreateIndexer(ctx, httpapi.ManagedIndexerCreate(in)))
}

func (app *App) UpdateIndexer(ctx context.Context, id, tag string, in gen.IndexerUpdate) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.UpdateIndexer(ctx, id, tag, httpapi.ManagedIndexerUpdate(in)))
}

func (app *App) DeleteIndexer(ctx context.Context, id, tag string) error {
	return httpapi.ManagedProblem(app.managed.DeleteIndexer(ctx, id, tag))
}

func (app *App) TestIndexer(ctx context.Context, id string) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.TestIndexer(ctx, id))
}

func (app *App) GetIndexerCaptcha(ctx context.Context, id string) (gen.IndexerCaptcha, error) {
	captcha, err := app.managed.GetIndexerCaptcha(ctx, id)
	return gen.IndexerCaptcha{Image: captcha.Image, ContentType: captcha.ContentType, CreatedAt: captcha.CreatedAt}, httpapi.ManagedProblem(err)
}

func (app *App) SolveIndexerCaptcha(ctx context.Context, id, answer string) (gen.Indexer, string, error) {
	return httpapi.ManagedIndexerResponse(app.managed.SolveIndexerCaptcha(ctx, id, answer))
}

func (app *App) ListNativeIndexerDrivers(context.Context) ([]gen.NativeIndexerDriver, error) {
	return httpapi.NativeIndexerDrivers(), nil
}

func (app *App) setupManagedIndexers() {
	if app.outbound == nil {
		app.outbound = settings.New(app.store, app.nodeID)
	}
	app.managed = managed.New(app.store, app.clock, app.auditTransact, app.schedules, app.outbound.Resolve, app.wakeIRC,
		func(ctx context.Context, catalog *ent.Client, id string) error {
			_, _, err := ircDefinition(ctx, catalog, id)
			return err
		})
}

func valueOr[T any](value *T, fallback T) T {
	if value == nil {
		return fallback
	}
	return *value
}
