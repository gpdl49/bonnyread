package tv

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (work *DownloadAttempt) CleanupClient(ctx context.Context) error {
	cleanup := downloads.NewCleanupAttempt(work.search.db, work.downloadDir, work.Job.Args.Target,
		true, work.Job.CreatedAt, workflow.ObservationDelay, work.complete, work.ports.TorrentClient,
		work.Job.Args.TorrentTarget, work.Job.Args.UsenetTarget, work.usenetTarget,
		func(ctx context.Context, tx *store.Tx) error {
			return work.search.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow)
		},
		func() (downloads.UsenetRemover, bool) {
			remover, ok := work.downloader.(downloads.UsenetRemover)
			return remover, ok
		},
		// Pack evidence is checked before releasing its imported source.
		func(ctx context.Context, row *ent.Download) error {
			err := importing.ReleaseImportedSource(ctx, work.search.db, work.roots.RLocker(), work.files, row, func(ctx context.Context, row *ent.Download) error {
				return VerifyImportedPack(ctx, work.search.db.Catalog, row)
			})
			if errors.Is(err, placement.ErrConflict) {
				return downloads.ErrUnverifiedImport
			}
			return err
		},
		work.overlapsLibrary,
		func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
			return PublishDownload(ctx, tx, row, "updated")
		},
		func(ctx context.Context, tx *store.Tx, id string, version int64) error {
			return store.PublishChange(ctx, tx, "activity", "download", id, "updated", version)
		},
		func(ctx context.Context, tx *store.Tx, row *ent.Download) error {
			return work.enqueueSeed(ctx, tx, row, 0)
		})
	return cleanup.Run(ctx)
}
