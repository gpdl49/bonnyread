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
		return app.scans.Prober()
	}, root, entry)
}

func (app *App) probeSource(ctx context.Context, source string) (libraryscan.MediaInfo, error) {
	return probe.Source(ctx, app.store, func() libraryscan.Prober {
		if app.scans == nil {
			return nil
		}
		return app.scans.ImportProber()
	}, app.downloadDir, source)
}

func (app *App) subtitleObserver() libraryscan.SubtitleObserver {
	return libraryscan.SubtitleObserver{
		HasProber: func() bool { return app.scans != nil && app.scans.Prober() != nil },
		ProbeFile: app.probeFile,
	}
}
