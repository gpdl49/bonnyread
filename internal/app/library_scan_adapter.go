package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"
	"log/slog"

	moviework "github.com/gpdl49/bonnyread/internal/kinds/movie"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

const scanGrace = libraryscan.DefaultGrace

// Tests substitute watch timing before constructing the app.
var (
	scanDebounce    = libraryscan.DefaultDebounce
	scanLeaseTTL    = libraryscan.DefaultLeaseTTL
	scanLeaseFollow = libraryscan.DefaultLeaseFollow
)

func (app *App) scanService() *scanning.Service {
	if app.scans != nil {
		return app.scans
	}
	return app.newScanService()
}

func (app *App) newScanService() *scanning.Service {
	return scanning.New(app.store, app.rootMu.RLocker(), app.auditTransact, scanGrace, scanning.Hooks{
		Parser:    func() releaseparser.Engine { return app.releaseParser },
		Subtitles: app.subtitleObserver, ProbeFile: app.probeFile,
		ExtraDeleted: func(ctx context.Context, tx *store.Tx, row *ent.CatalogFileExtra, rootID string) error {
			return importing.NotifyExtra(ctx, tx, contract.ExtraDeleted, "library_scan", row, rootID)
		},
	}, moviework.Scanner{}, tv.Scanner{})
}

func (app *App) setupScans(nodeID string) {
	service := app.newScanService()
	service.ConfigureWatchers(scanning.WatchOptions{
		NodeID: nodeID, TTL: scanLeaseTTL, Follow: scanLeaseFollow, Debounce: scanDebounce,
		Prober: libraryscan.FindFFprobe(), ImportProber: findImportProber(),
	})
	app.scans = service
}

func (app *App) startScans(ctx context.Context) {
	if app.scans != nil {
		app.scans.Start(ctx)
	}
}

func (app *App) stopScans() {
	if app.scans != nil {
		app.scans.Stop()
	}
}

func (app *App) SuppressWatch(rootID, rel string) {
	if app.scans != nil {
		app.scans.SuppressWatch(rootID, rel)
	}
}

func (app *App) refreshWatchers(ctx context.Context) {
	if app.scans == nil {
		return
	}
	if err := app.scans.SyncWatchers(ctx); err != nil {
		slog.Warn("Could not refresh library watchers", "error", err)
	}
}
