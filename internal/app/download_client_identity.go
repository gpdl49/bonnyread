package app

import (
	"context"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// Capture routing only for a new reservation in its grab transaction.
func (app *App) captureNZBFastTarget(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	if app.nzbfastTarget == "" {
		return nil
	}
	if err := tx.Catalog.Download.UpdateOneID(row.ID).SetUsenetTarget(app.nzbfastTarget).Exec(ctx); err != nil {
		return err
	}
	row.UsenetTarget = app.nzbfastTarget
	return nil
}

func recordBlockedSubmission(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	if row.Detail == downloads.DetailClientTargetChanged {
		return nil
	}
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase,
		func(update *ent.DownloadUpdateOne) { update.SetDetail(downloads.DetailClientTargetChanged) })
	if err != nil {
		return err
	}
	if err := downloads.RecordClientTargetBlocked(ctx, tx, row.ID, "submission"); err != nil {
		return err
	}
	return publishDownloadRow(ctx, tx, updated, updated.Version)
}

const clientTargetRetry = time.Minute

func (work attempt) blockClientSubmission(ctx context.Context, row *ent.Download) error {
	return work.deferClientSubmission(ctx, row, false)
}

// unsent is set only by the attempt which just claimed an add and detected
// the routing change before calling Add. If this write cannot commit, the
// original intent remains observation-only.
func (work attempt) deferClientSubmission(ctx context.Context, row *ent.Download, unsent bool) error {
	return waitForClientTarget(ctx, work.app.store, work.fence, work.job, func(tx *store.Tx) error {
		if err := work.checkKeys(ctx, tx); err != nil {
			return err
		}
		if unsent {
			if err := tx.Catalog.Download.UpdateOneID(row.ID).
				Where(download.VersionEQ(row.Version), download.DetailEQ("add_intent_persisted"), download.AddIntent(true)).
				SetAddIntent(false).Exec(ctx); err != nil {
				return err
			}
		}
		return recordBlockedSubmission(ctx, tx, row)
	})
}

func waitForClientTarget[T river.JobArgs](ctx context.Context, db *store.Store, fence store.Fence, job *river.Job[T], record func(*store.Tx) error) error {
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		if err := db.CheckFence(ctx, tx, fence, job.JobRow); err != nil {
			return err
		}
		return record(tx)
	}); err != nil {
		return err
	}
	return river.JobSnooze(clientTargetRetry)
}

// Reconcile old job arguments with the Download. Some torrent jobs already
// carried the grab-time identity even if the row did not have it.
func (work attempt) restoreTorrentTarget(ctx context.Context, row *ent.Download) (*ent.Download, error) {
	if row.TorrentTarget != "" || work.job.Args.TorrentTarget == "" {
		return row, nil
	}
	target := work.job.Args.TorrentTarget
	var updated *ent.Download
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		var err error
		updated, err = tx.Catalog.Download.UpdateOneID(row.ID).Where(download.VersionEQ(row.Version),
			download.Or(download.TorrentTargetEQ(""), download.TorrentTargetIsNil())).
			SetTorrentTarget(target).AddVersion(1).Save(ctx)
		return err
	})
	return updated, err
}

func (work attempt) rememberObservedUsenetTarget(ctx context.Context, row *ent.Download, found nzbfast.Observation) (*ent.Download, error) {
	if row.UsenetTarget != "" || work.app.nzbfastTarget == "" || !found.HasExactMarker() {
		return row, nil
	}
	var updated *ent.Download
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		var err error
		updated, err = downloads.BindObservedUsenetTarget(ctx, tx, row, work.app.nzbfastTarget)
		return err
	})
	return updated, err
}
