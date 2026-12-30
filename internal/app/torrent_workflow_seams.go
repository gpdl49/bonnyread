package app

import (
	"context"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// R8d binds the movie continuation for callers still in the app.
func (app *App) enqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
	return app.movieSearch().EnqueueSeed(ctx, tx, row, delay)
}

func (work attempt) enqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
	return work.app.movieSearch().EnqueueSeed(ctx, tx, row, delay)
}

// R8d binds the movie seeding enqueue while TV retains its caller.
// startSeeding hands an imported torrent to the seeding manager (DLD-095)
// and evaluates it at once (DLD-105).
func (work attempt) startSeeding(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	if row.ClientID == "" {
		// A blackhole download has no client torrent: its retention axis
		// stays none and nothing is ever removed (DLD-030).
		return nil
	}
	update := tx.Catalog.Download.UpdateOneID(row.ID).SetRetention(download.RetentionSeeding).SetRetentionDetail(downloads.RetentionSeeding)
	if row.TorrentTarget == "" {
		update.SetTorrentTarget(work.job.Args.TorrentTarget)
	}
	updated, err := update.Save(ctx)
	if err != nil {
		return err
	}
	return work.enqueueSeed(ctx, tx, updated, 0)
}

// seed is the seeding manager's evaluation of one Download (DLD-098).
func (work attempt) overlapsLibrary(ctx context.Context, savePath string) bool {
	return libraryroots.OverlapsLibrary(ctx, work.app.store.Catalog, savePath)
}

func (app *App) libraryShares(ctx context.Context, row *ent.Download) (bool, error) {
	return libraryroots.LibraryShares(ctx, app.store, app.downloadDir, row)
}
