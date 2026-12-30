package movie

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (work *DownloadAttempt) CleanRetired(ctx context.Context) error {
	work.roots.RLock()
	defer work.roots.RUnlock()
	return importing.CleanRetired(ctx, work.db, work.Job.Args.Target, work.keepCompleted, work.files, work.checkFence, work.complete)
}

// CleanupClient uses the movie publication path while keeping pack evidence
// available for a job whose stored download has TV pack placement.
func (work *DownloadAttempt) CleanupClient(ctx context.Context) error {
	cleanup := downloads.NewCleanupAttempt(work.db, work.downloadDir, work.Job.Args.Target, false,
		work.Job.CreatedAt, ObservationDelay, work.complete, work.ports.TorrentClient,
		work.Job.Args.TorrentTarget, work.Job.Args.UsenetTarget, work.usenetTarget,
		func(ctx context.Context, tx *store.Tx) error {
			return work.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow)
		},
		func() (downloads.UsenetRemover, bool) {
			remover, ok := work.downloader.(downloads.UsenetRemover)
			return remover, ok
		},
		func(ctx context.Context, row *ent.Download) error {
			err := importing.ReleaseImportedSource(ctx, work.db, work.roots.RLocker(), work.files, row, work.ports.VerifyPack)
			if errors.Is(err, placement.ErrConflict) {
				return downloads.ErrUnverifiedImport
			}
			return err
		},
		work.overlapsLibrary, nil,
		func(ctx context.Context, tx *store.Tx, id string, version int64) error {
			return store.PublishChange(ctx, tx, "activity", "download", id, "updated", version)
		},
		func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
			return work.enqueueSeed(ctx, tx, row, 0)
		})
	return cleanup.Run(ctx)
}
