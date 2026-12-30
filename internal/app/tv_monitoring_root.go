package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const (
	tvMonitoringRootID      = tv.MonitoringRootID
	tvMonitoringSlotID      = tv.MonitoringSlotID
	tvMonitoringProfileName = tv.MonitoringProfileName
)

var errTVLibraryMismatch = tv.ErrLibraryMismatch

// R8d composes the TV root startup hooks.
func (app *App) setupTVMonitoringRoot(ctx context.Context, configured string) error {
	return httpapi.RootProblem(tv.SetupMonitoringRoot(ctx, app.store, configured,
		func(ctx context.Context, path string, roots []*ent.RootFolder, exclude string) error {
			return app.rootService().ValidateRootLocation(ctx, path, roots, exclude)
		}))
}

func (app *App) checkTVLibraryPath(ctx context.Context, configured string) error {
	return tv.CheckLibraryPath(ctx, app.store, configured)
}

func (app *App) ensureTVRequestSlot(ctx context.Context) error {
	return tv.EnsureRequestSlot(ctx, app.store)
}
