package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) tvMonitoringRoot() *tv.MonitoringRoot {
	return tv.NewMonitoringRoot(app.store, func(ctx context.Context, path string, roots []*ent.RootFolder, exclude string) error {
		return app.rootService().ValidateRootLocation(ctx, path, roots, exclude)
	}, httpapi.RootProblem)
}

func (app *App) checkTVLibraryPath(ctx context.Context, configured string) error {
	return tv.CheckLibraryPath(ctx, app.store, configured)
}
