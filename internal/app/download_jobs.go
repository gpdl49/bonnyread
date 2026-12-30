package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

func (app *App) downloadWorkers() *downloads.Jobs {
	if app.downloadJobs != nil {
		return app.downloadJobs
	}
	return app.newDownloadWorkers()
}

func (app *App) newDownloadWorkers() *downloads.Jobs {
	return downloads.NewJobs(app.store, app.downloadDir, &app.clientSnapshots, app.torrentClient,
		func() func(context.Context) error {
			mapped, ok := app.downloader.(torrenttransport.MappedNZBFast)
			if !ok || mapped.Client == nil {
				return nil
			}
			return mapped.Client.CheckVersion
		}, func() bool {
			_, unconfigured := app.downloader.(unconfiguredDownloader)
			return !unconfigured
		}, app.schedules, app.clock,
		// R7b/R8 moves the kind-specific hold handling behind catalogue ports.
		app.resolveDownloadHolds,
		func(ctx context.Context, tx *store.Tx, id string, version int64) error {
			return publishChange(ctx, tx, "activity", "download", id, "updated", version)
		})
}
