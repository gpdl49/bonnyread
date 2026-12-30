package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/library/probe"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) probeFile(ctx context.Context, root *ent.RootFolder, entry libraryscan.Entry) (libraryscan.MediaInfo, error) {
	return probe.File(ctx, app.store, func() libraryscan.Prober {
		if app.scans == nil {
			return nil
		}
		return app.scans.prober
	}, root, entry)
}

func (app *App) probeSource(ctx context.Context, source string) (libraryscan.MediaInfo, error) {
	return probe.Source(ctx, app.store, func() libraryscan.Prober {
		if app.scans == nil {
			return nil
		}
		return app.scans.importProber
	}, app.downloadDir, source)
}
