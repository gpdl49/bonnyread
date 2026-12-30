package app

import (
	"context"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/bundle"
	"github.com/gpdl49/bonnyread/internal/platform/plugins/manager"
)

func (app *App) pluginOutbound(ctx context.Context, plugin bundle.Kind, cfg manager.ConfigRef) (*httpx.Proxy, *httpx.Solver, string, error) {
	var kind settings.RequestKind
	switch plugin {
	case bundle.Indexer, bundle.AnnounceParser, bundle.DDLHost:
		kind = settings.Trackers()
	case bundle.SubtitleProvider:
		kind = settings.Metadata()
	case bundle.NotificationTarget:
		kind = settings.Notifications()
	default:
		return nil, nil, "", fmt.Errorf("unsupported outbound plug-in kind %q", plugin)
	}
	return app.outbound.Resolve(ctx, kind, cfg.ProxyID, cfg.SolverID)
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
