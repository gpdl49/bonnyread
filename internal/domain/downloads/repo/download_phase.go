package repo

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// DetailVanished is the typed reason of the vanish rule (DLD-039).
const DetailVanished = "vanished"

// Vanish thresholds (DLD-039): the item must be missing from at least this
// many consecutive complete snapshots spanning at least VanishSpan.
const (
	VanishPolls = 3
	VanishSpan  = 3 * time.Minute
)

// DownloadRetentionAllowed reports whether DLD-045 allows a retention change.
// Retention moves independently of phase (DLD-041).
func DownloadRetentionAllowed(from, to download.Retention) bool {
	if from == to || to == download.RetentionVanished {
		return true
	}
	switch from {
	case download.RetentionNone:
		// Acknowledgement; a Usenet job removed straight after import or
		// failure may skip active.
		return to == download.RetentionActive || to == download.RetentionRemoved
	case download.RetentionActive:
		return to == download.RetentionSeeding || to == download.RetentionRemoved || to == download.RetentionNone
	case download.RetentionSeeding:
		// Only the seeding manager or a user action stops or removes.
		return to == download.RetentionStopped || to == download.RetentionRemoved
	case download.RetentionStopped:
		return to == download.RetentionRemoved || to == download.RetentionSeeding
	}
	return false
}

// VanishDownload applies the DLD-039 vanish rule. A Download still in
// submitting or downloading becomes abandoned(vanished); one past
// downloading keeps its phase and sets retention=vanished. A terminal
// Download that was still held by the client also sets retention=vanished.
// No blocklist entry or search follows.
func VanishDownload(ctx context.Context, tx *store.Tx, id string, version int64) error {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return err
	}
	if row.Version != version {
		return downloadrow.ErrDownloadMoved
	}
	update := tx.Catalog.Download.Update().
		Where(download.IDEQ(id), download.VersionEQ(version), download.PhaseEQ(row.Phase)).
		SetAbsentPolls(0).ClearAbsentSince().AddVersion(1)
	switch row.Phase {
	case download.PhaseSubmitting, download.PhaseDownloading:
		update.SetPhase(download.PhaseAbandoned).SetDetail(DetailVanished).
			SetRetention(download.RetentionVanished).SetRetentionDetail(DetailVanished)
	default:
		update.SetRetention(download.RetentionVanished).SetRetentionDetail(DetailVanished)
	}
	n, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return downloadrow.ErrDownloadMoved
	}
	return nil
}

// RecordDownloadAbsence records that a complete client snapshot taken at at
// lacked the Download's item (DLD-039; incomplete snapshots must not be
// recorded, DLD-020). Once the item has been missing from VanishPolls
// consecutive complete snapshots spanning VanishSpan, it applies
// VanishDownload in the same transaction and reports true. A Download whose
// retention is already vanished or removed is left alone.
func RecordDownloadAbsence(ctx context.Context, tx *store.Tx, id string, version int64, at time.Time) (bool, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return false, err
	}
	if row.Version != version {
		return false, downloadrow.ErrDownloadMoved
	}
	if row.Retention == download.RetentionVanished || row.Retention == download.RetentionRemoved {
		return false, nil
	}
	since := at
	if row.AbsentSince != nil {
		since = *row.AbsentSince
	}
	polls := row.AbsentPolls + 1
	if polls >= VanishPolls && at.Sub(since) >= VanishSpan {
		return true, VanishDownload(ctx, tx, id, version)
	}
	// The counter is observation state: it does not bump version.
	n, err := tx.Catalog.Download.Update().
		Where(download.IDEQ(id), download.VersionEQ(version)).
		SetAbsentPolls(polls).SetAbsentSince(since).Save(ctx)
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, downloadrow.ErrDownloadMoved
	}
	return false, nil
}

// ClearDownloadAbsence resets the absence counter when a snapshot sees the
// item again. It does not bump version.
func ClearDownloadAbsence(ctx context.Context, tx *store.Tx, id string) error {
	return tx.Catalog.Download.Update().Where(download.IDEQ(id), download.AbsentPollsGT(0)).
		SetAbsentPolls(0).ClearAbsentSince().Exec(ctx)
}
