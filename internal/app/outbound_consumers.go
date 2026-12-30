package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/manager"
)

func (app *App) pluginOutbound(ctx context.Context, cfg manager.ConfigRef) (*httpx.Proxy, *httpx.Solver, error) {
	return app.outbound.Resolve(ctx, cfg.ProxyID, cfg.SolverID)
}

func (app *App) closeOutboundHTTP() {
	if app.managed != nil {
		app.managed.CloseIdleConnections()
	}
	if app.tvdb != nil {
		app.tvdb.CloseIdleConnections()
	}
	if app.tmdb != nil {
		app.tmdb.CloseIdleConnections()
	}
}
