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

// R8d composes kind callbacks for scans with the shared root lock.
func (app *App) newScanService() *scanning.Service {
	return scanning.New(app.store, app.rootMu.RLocker(), app.auditTransact, scanGrace, scanning.Hooks{
		Parser: func() releaseparser.Engine { return app.releaseParser },
		MovieCatalog: func(ctx context.Context, root *ent.RootFolder, input *libraryscan.Input) error {
			return moviework.ScanCatalog(ctx, app.store.Catalog, root, input)
		}, TVCatalog: func(ctx context.Context, root *ent.RootFolder, input *libraryscan.Input) error {
			return tv.ScanCatalog(ctx, app.store.Catalog, root, input)
		}, Subtitles: app.subtitleObserver,
		EvidenceName: scanEvidenceName, ProbeFile: app.probeFile, FileQuality: fileQuality, FollowSlotPath: moviework.FollowSlotPath, FileDeletedNotice: fileDeletedNotice,
		LinkTV: tv.LinkScannedFile, LinkMovie: moviework.LinkScannedFile, PublishTVCoverage: tv.PublishCoverage, PublishFiles: moviework.PublishFiles,
		ExtraDeleted: func(ctx context.Context, tx *store.Tx, row *ent.CatalogFileExtra, rootID string) error {
			return importing.NotifyExtra(ctx, tx, contract.ExtraDeleted, "library_scan", row, rootID)
		},
	})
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
