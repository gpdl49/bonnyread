package downloads

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// The client_cleanup job removes an NZBFast item after an import, a failure or
// a user's removal (DLD-104, DLD-094), and finds a torrent whose add was still
// in flight when a user ended its Download. The pending removal is the
// Download's removal column, so a lost job is re-enqueued by housekeeping.

const ClientCleanupAction = "client_cleanup"

const (
	// RetentionKeptUnverified keeps NZBFast data whose library copy no longer
	// matches the import journal.
	RetentionKeptUnverified = "data_kept_library_file_changed"
	cleanupRetry            = time.Minute
)

// cleanupAbsentGrace is how long an item whose add was never acknowledged is
// looked for before it is taken as never added.
var cleanupAbsentGrace = 2 * time.Minute

// UsenetRemover is the part of the NZBFast client that removes items.
type UsenetRemover interface {
	Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error)
	Remove(ctx context.Context, marker, knownID string, deleteData bool) (bool, error)
}

var _ UsenetRemover = torrenttransport.MappedNZBFast{}

// planUsenetCleanup records that a finished Download's NZBFast item is to be
// removed and schedules it. It does nothing for a torrent, or for a Download
// that never sent an add.
func (cleanup *Cleanup) PlanUsenetCleanup(ctx context.Context, tx *store.Tx, id string, removal download.Removal) error {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return err
	}
	if row.TorrentTarget != "" || !row.AddIntent || store.CheckTVDownloadResumable(row) != nil ||
		row.Retention == download.RetentionRemoved || row.Retention == download.RetentionVanished {
		return nil
	}
	// The client holds the item until the delete is acknowledged (DLD-045).
	updated, err := tx.Catalog.Download.UpdateOneID(id).SetRemoval(removal).
		SetRetention(download.RetentionActive).Save(ctx)
	if err != nil {
		return err
	}
	return cleanup.enqueue(ctx, tx, updated)
}

// planImportedUsenetCleanup applies remove_completed (DLD-104).
func (cleanup *Cleanup) PlanImportedUsenetCleanup(ctx context.Context, tx *store.Tx, id string) error {
	if cleanup.keepCompleted {
		return nil
	}
	return cleanup.PlanUsenetCleanup(ctx, tx, id, download.RemovalRemoveData)
}

// planFailedUsenetCleanup applies remove_failed and the failing policy's
// client disposition (DLD-058, DLD-104).
func (cleanup *Cleanup) PlanFailedUsenetCleanup(ctx context.Context, tx *store.Tx, id, reason string) error {
	if cleanup.keepFailed {
		return nil
	}
	options, fromPolicy, err := PolicyFailOptions(ctx, tx, id, reason)
	if err != nil {
		return err
	}
	removal := download.RemovalRemoveData
	if fromPolicy {
		switch options.ClientDisposition {
		case policy.DispositionKeep, policy.DispositionStop:
			return nil
		case policy.DispositionRemove:
			removal = download.RemovalRemove
		}
	}
	return cleanup.PlanUsenetCleanup(ctx, tx, id, removal)
}

func (work *CleanupAttempt) Run(ctx context.Context) error {
	row, err := work.store.Catalog.Download.Get(ctx, work.target)
	done := func() error { return work.complete(ctx, func(*store.Tx) error { return nil }) }
	if ent.IsNotFound(err) {
		return done()
	}
	if err != nil {
		return err
	}
	if !downloadrow.DownloadTerminal(row.Phase) || row.Retention == download.RetentionRemoved || row.Retention == download.RetentionVanished {
		return done()
	}
	if row.TorrentTarget != "" {
		return work.findUnacknowledgedTorrent(ctx, row)
	}
	if row.Removal == nil {
		return done()
	}
	if work.usenetTarget == "" || (row.UsenetTarget != "" && row.UsenetTarget != work.usenetTarget) ||
		(work.queuedUsenetTarget != "" && row.UsenetTarget != work.queuedUsenetTarget) {
		return work.recordBlockedCleanup(ctx, row)
	}
	remover, ok := work.remover()
	if !ok {
		return work.recordBlockedCleanup(ctx, row)
	}
	known := row.ClientID
	if known == "" {
		known = row.HeldClientID
	}
	if row.UsenetTarget == "" {
		// A pre-upgrade row can gain an endpoint from an exact, unambiguous
		// marker read. Until that proof commits, neither local release nor
		// client removal may run.
		found, err := remover.Observe(ctx, row.ID, known)
		if err != nil {
			return river.JobSnooze(cleanupRetry)
		}
		if !found.HasExactMarker() {
			return work.recordBlockedCleanup(ctx, row)
		}
		err = work.store.Transact(ctx, func(tx *store.Tx) error {
			if err := work.checkAttempt(ctx, tx); err != nil {
				return err
			}
			row, err = BindObservedUsenetTarget(ctx, tx, row, work.usenetTarget)
			return err
		})
		if err != nil {
			return err
		}
	}
	deleteData := *row.Removal == download.RemovalRemoveData
	detail := RemovalDetail(deleteData)
	if deleteData && row.Phase == download.PhaseImported {
		// DLD-104: data goes only after the importer has placed it. Releasing
		// the source verifies the library file against the journal.
		switch err := work.releaseSource(ctx, row); {
		case errors.Is(err, ErrUnverifiedImport):
			deleteData, detail = false, RetentionKeptUnverified
		case err != nil:
			slog.WarnContext(ctx, "Could not verify an import before removing it from NZBFast", "download", row.ID, "error", err)
			return river.JobSnooze(cleanupRetry)
		}
	}
	if deleteData {
		for _, category := range []string{nzbfast.MovieCategory, nzbfast.TVCategory} {
			if work.overlapsLibrary(ctx, filepath.Join(work.downloadDir, category, row.ID)) {
				deleteData, detail = false, RetentionKeptOutside
			}
		}
	}
	found, err := remover.Remove(ctx, row.ID, known, deleteData)
	if err != nil {
		slog.WarnContext(ctx, "Could not remove a download from NZBFast", "download", row.ID, "error", err)
		return river.JobSnooze(cleanupRetry)
	}
	// An acknowledged item that is already gone counts as removed. One that
	// was never acknowledged may still be on its way.
	if !found && known == "" {
		if time.Since(work.createdAt) < cleanupAbsentGrace {
			return river.JobSnooze(work.pollDelay * 5)
		}
		return work.recordCleanup(ctx, row, func(update *ent.DownloadUpdateOne) {
			update.ClearRemoval().SetRetention(download.RetentionNone)
		})
	}
	return work.recordCleanup(ctx, row, func(update *ent.DownloadUpdateOne) {
		update.SetRetention(download.RetentionRemoved).SetDataDeleted(deleteData && found).SetRetentionDetail(detail)
	})
}

func (work *CleanupAttempt) recordBlockedCleanup(ctx context.Context, row *ent.Download) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		if row.RetentionDetail == DetailClientTargetChanged {
			return nil
		}
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase,
			func(update *ent.DownloadUpdateOne) { update.SetRetentionDetail(DetailClientTargetChanged) })
		if err != nil {
			return err
		}
		if err := RecordClientTargetBlocked(ctx, tx, row.ID, "cleanup"); err != nil {
			return err
		}
		if work.tv {
			return work.publishTV(ctx, tx, updated)
		}
		return work.publishActivity(ctx, tx, row.ID, updated.Version)
	})
}

// recordCleanup writes the outcome of a removal and publishes it on the
// Download's own resource.
func (work *CleanupAttempt) recordCleanup(ctx context.Context, row *ent.Download, change func(*ent.DownloadUpdateOne)) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, change)
		if err != nil {
			return err
		}
		if updated.Detail == model.DownloadTitleRemoved && updated.Retention == download.RetentionRemoved {
			if err := tx.Catalog.Download.DeleteOne(updated).Exec(ctx); err != nil {
				return err
			}
			return work.publishActivity(ctx, tx, updated.ID, updated.Version)
		}
		if work.tv {
			return work.publishTV(ctx, tx, updated)
		}
		return work.publishActivity(ctx, tx, row.ID, updated.Version)
	})
}

// findUnacknowledgedTorrent looks by marker for a torrent whose add was not
// acknowledged before a user ended its Download, and hands it to the seeding
// manager.
func (work *CleanupAttempt) findUnacknowledgedTorrent(ctx context.Context, row *ent.Download) error {
	done := func() error { return work.complete(ctx, func(*store.Tx) error { return nil }) }
	if row.ClientID != "" {
		return done()
	}
	connection, err := work.connection(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != row.TorrentTarget ||
		(work.queuedTorrentTarget != "" && row.TorrentTarget != work.queuedTorrentTarget) {
		return work.recordBlockedCleanup(ctx, row)
	}
	if connection.Blackhole != nil {
		return done()
	}
	found, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Marker: row.ID})
	if err != nil || !found.OK || !found.Complete {
		return river.JobSnooze(cleanupRetry)
	}
	expected, err := TorrentAddIdentity(ctx, work.store.Catalog, row.ID)
	if err != nil {
		return err
	}
	match, ambiguous := found.Match(dlclient.ClientRef(expected), row.ID)
	if ambiguous && row.Detail == DetailSuperseded {
		return river.JobSnooze(cleanupRetry)
	}
	if match == nil || ambiguous {
		if time.Since(work.createdAt) < cleanupAbsentGrace {
			return river.JobSnooze(work.pollDelay * 5)
		}
		if row.Detail == DetailSuperseded && row.Removal != nil {
			return work.recordCleanup(ctx, row, func(update *ent.DownloadUpdateOne) { update.ClearRemoval() })
		}
		if row.Detail == model.DownloadTitleRemoved && !ambiguous {
			return work.recordCleanup(ctx, row, func(update *ent.DownloadUpdateOne) { update.SetRetention(download.RetentionRemoved) })
		}
		if row.RetentionDetail == DetailClientTargetChanged {
			return work.recordCleanup(ctx, row, func(update *ent.DownloadUpdateOne) { update.ClearRetentionDetail() })
		}
		return done()
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
			update.SetClientID(string(match.Ref)).SetRetention(download.RetentionSeeding).SetRetentionDetail(RetentionSeeding)
			if row.Detail == DetailSuperseded {
				private := MergePrivate(row.Private, match.Private)
				update.SetNillablePrivate(private)
				if !KnownPublic(private) {
					update.ClearRemoval()
				}
			}
		})
		if err != nil {
			return err
		}
		if err := work.publishActivity(ctx, tx, row.ID, updated.Version); err != nil {
			return err
		}
		return work.enqueueSeed(ctx, tx, updated)
	})
}

// registerClientCleanup re-enqueues NZBFast removals whose job was lost.
func (cleanup *Cleanup) Register(register func(string, time.Duration, func(context.Context) (housekeeping.Result, error)) error) error {
	return register("downloads.client_cleanup", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		err := cleanup.store.Transact(ctx, func(tx *store.Tx) error {
			rows, err := tx.Catalog.Download.Query().Where(
				download.PhaseIn(downloadrow.DownloadTerminalPhases...),
				download.Or(
					download.And(download.RetentionEQ(download.RetentionActive), download.RemovalNotNil(),
						download.Or(download.TorrentTargetIsNil(), download.TorrentTargetEQ(""))),
					download.And(download.Or(download.RetentionDetailEQ(DetailClientTargetChanged), download.DetailEQ(model.DownloadTitleRemoved)),
						download.AddIntent(true), download.TorrentTargetNotNil(), download.TorrentTargetNEQ(""),
						download.Or(download.ClientIDIsNil(), download.ClientIDEQ(""))),
				)).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := cleanup.enqueue(ctx, tx, row); err != nil {
					return err
				}
			}
			return nil
		})
		return housekeeping.Result{}, err
	})
}
