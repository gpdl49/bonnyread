package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (app *App) enqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
	return workflow.EnqueueSeed(ctx, tx, row, delay, func() string { return app.server.OwnerName }, app.enqueue)
}

func (app *App) seed(ctx context.Context, work workflow.Attempt) error {
	return work.Seed(ctx, app.store, workflow.SeedRuntime{
		DownloadDir: app.downloadDir, TorrentClient: app.torrentClient, Clock: app.clock, Snapshots: &app.clientSnapshots,
		Network: app.downloadNetwork, Enqueue: app.enqueueSeed,
	})
}
