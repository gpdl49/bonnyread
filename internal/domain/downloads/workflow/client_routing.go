package workflow

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

type ClientRouting struct {
	attempt                 Attempt
	db                      *store.Store
	usenetTarget            string
	recordBlockedSubmission func(context.Context, *store.Tx, *ent.Download) error
}

func (work Attempt) ClientRouting(db *store.Store, usenetTarget string,
	recordBlockedSubmission func(context.Context, *store.Tx, *ent.Download) error,
) ClientRouting {
	return ClientRouting{attempt: work, db: db, usenetTarget: usenetTarget, recordBlockedSubmission: recordBlockedSubmission}
}

func (work ClientRouting) BlockSubmission(ctx context.Context, row *ent.Download) error {
	return work.DeferSubmission(ctx, row, false)
}

// unsent is set only by the attempt which just claimed an add and detected
// the routing change before calling Add. If this write cannot commit, the
// original intent remains observation-only.
func (work ClientRouting) DeferSubmission(ctx context.Context, row *ent.Download, unsent bool) error {
	return WaitForClientTarget(ctx, work.db, work.attempt.Fence, work.attempt.Job, func(tx *store.Tx) error {
		if err := work.attempt.CheckKeys(ctx, tx); err != nil {
			return err
		}
		if unsent {
			if err := tx.Catalog.Download.UpdateOneID(row.ID).
				Where(download.VersionEQ(row.Version), download.DetailEQ("add_intent_persisted"), download.AddIntent(true)).
				SetAddIntent(false).Exec(ctx); err != nil {
				return err
			}
		}
		return work.recordBlockedSubmission(ctx, tx, row)
	})
}

// Reconcile old job arguments with the Download. Some torrent jobs already
// carried the grab-time identity even if the row did not have it.
func (work ClientRouting) RestoreTorrentTarget(ctx context.Context, row *ent.Download) (*ent.Download, error) {
	if row.TorrentTarget != "" || work.attempt.Job.Args.TorrentTarget == "" {
		return row, nil
	}
	target := work.attempt.Job.Args.TorrentTarget
	var updated *ent.Download
	err := work.db.Transact(ctx, func(tx *store.Tx) error {
		if err := work.db.CheckFence(ctx, tx, work.attempt.Fence, work.attempt.Job.JobRow); err != nil {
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

func (work ClientRouting) RememberObservedUsenetTarget(ctx context.Context, row *ent.Download, found nzbfast.Observation) (*ent.Download, error) {
	if row.UsenetTarget != "" || work.usenetTarget == "" || !found.HasExactMarker() {
		return row, nil
	}
	var updated *ent.Download
	err := work.db.Transact(ctx, func(tx *store.Tx) error {
		if err := work.db.CheckFence(ctx, tx, work.attempt.Fence, work.attempt.Job.JobRow); err != nil {
			return err
		}
		var err error
		updated, err = downloads.BindObservedUsenetTarget(ctx, tx, row, work.usenetTarget)
		return err
	})
	return updated, err
}
