package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/manager"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
)

func (app *App) outboundIndexer(ctx context.Context, row *ent.Indexer, purpose string) (acquisition.IndexerDriver, error) {
	metrics.Secrets.Add(row.APIKey)
	proxy, solver, err := app.outbound.Resolve(ctx, row.ProxyID, row.SolverID)
	if err != nil {
		return nil, err
	}
	return acquisition.BuildOutboundIndexer(row, proxy, solver,
		func(ctx context.Context) error { return app.awaitIndexerSlot(ctx, row, purpose) },
		map[indexer.Driver]acquisition.EgressDriverFactory{
			indexer.DriverCardigann: func(proxy *httpx.Proxy, solver *httpx.Solver, replay func(context.Context) error) (acquisition.IndexerDriver, error) {
				return app.cardigannIndexer(ctx, row, proxy, solver, replay)
			},
			indexer.DriverNative: func(proxy *httpx.Proxy, solver *httpx.Solver, replay func(context.Context) error) (acquisition.IndexerDriver, error) {
				return app.nativeIndexer(row, proxy, solver, replay)
			},
			indexer.DriverRss: func(proxy *httpx.Proxy, solver *httpx.Solver, replay func(context.Context) error) (acquisition.IndexerDriver, error) {
				return newRSSIndexer(row, proxy, solver, replay)
			},
		})
}

func (app *App) pluginOutbound(ctx context.Context, cfg manager.ConfigRef) (*httpx.Proxy, *httpx.Solver, error) {
	return app.outbound.Resolve(ctx, cfg.ProxyID, cfg.SolverID)
}

func (app *App) closeOutboundHTTP() {
	if app.acquisition != nil {
		app.acquisition.CloseIdleConnections()
	}
	if app.tvdb != nil {
		app.tvdb.CloseIdleConnections()
	}
	if app.tmdb != nil {
		app.tmdb.CloseIdleConnections()
	}
}
