package workflow

import (
	"github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// EnqueueSeed schedules the next retention evaluation for a torrent.
func EnqueueSeed(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration, owner func() string, enqueue func(context.Context, *store.Tx, Args, time.Duration) (*rivertype.JobRow, error)) error {
	if row.RetentionDetail == downloads.DetailClientTargetChanged {
		current, err := torrenttransport.CurrentTarget(ctx, tx.Catalog)
		if err != nil || current == "" || current != row.TorrentTarget {
			return err
		}
	}
	pack, err := tx.Catalog.TVPackDownload.Query().Where(tvpackdownload.DownloadIDEQ(row.ID)).Exist(ctx)
	if err != nil {
		return err
	}
	var itemID int64
	if !pack {
		items, err := downloadrow.DownloadItemIDs(ctx, tx.Catalog, row.ID)
		if err != nil && !(errors.Is(err, downloadrow.ErrDownloadTargetsMissing) && row.Detail == model.DownloadTitleRemoved) {
			return err
		}
		if len(items) > 0 {
			itemID = items[0]
		}
	}
	_, err = enqueue(ctx, tx, Args{Action: "seed", ItemID: itemID, Target: row.ID,
		Owner: owner(), TorrentTarget: row.TorrentTarget}, delay)
	return err
}

// StartSeeding hands an imported torrent to the seeding manager (DLD-095)
// and evaluates it at once (DLD-105).
func StartSeeding(ctx context.Context, tx *store.Tx, row *ent.Download, target func() string, enqueue func(context.Context, *store.Tx, *ent.Download, time.Duration) error) error {
	if row.ClientID == "" {
		// A blackhole download has no client torrent: its retention axis
		// stays none and nothing is ever removed (DLD-030).
		return nil
	}
	update := tx.Catalog.Download.UpdateOneID(row.ID).SetRetention(download.RetentionSeeding).SetRetentionDetail(downloads.RetentionSeeding)
	if row.TorrentTarget == "" {
		update.SetTorrentTarget(target())
	}
	updated, err := update.Save(ctx)
	if err != nil {
		return err
	}
	return enqueue(ctx, tx, updated, 0)
}

type SeedRuntime struct {
	DownloadDir   string
	TorrentClient func(context.Context) (*torrenttransport.Connection, error)
	Clock         func() time.Time
	Snapshots     *downloads.ClientSnapshots
	Network       downloads.NetworkHealth
	Enqueue       func(context.Context, *store.Tx, *ent.Download, time.Duration) error
}

func (attempt Attempt) Seed(ctx context.Context, db *store.Store, runtime SeedRuntime) error {
	service := downloads.NewSeedingAttempt(db, runtime.DownloadDir, attempt.Job.Args.Target, attempt.Job.Args.TorrentTarget,
		func(ctx context.Context, fn func(*store.Tx) error) error { return attempt.Complete(ctx, db, fn) },
		runtime.TorrentClient, runtime.Clock, runtime.Snapshots, runtime.Network,
		func(ctx context.Context, row *ent.Download) (bool, error) {
			return roots.LibraryShares(ctx, db, runtime.DownloadDir, row)
		}, func(ctx context.Context, path string) bool {
			return roots.OverlapsLibrary(ctx, db.Catalog, path)
		}, runtime.Enqueue,
		func(ctx context.Context, tx *store.Tx, id string, version int64) error {
			return store.PublishChange(ctx, tx, "activity", "download", id, "updated", version)
		})
	return service.Run(ctx)
}
