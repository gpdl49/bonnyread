package app

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// The client_cleanup job removes an NZBFast item after an import, a failure or
// a user's removal (DLD-104, DLD-094), and finds a torrent whose add was still
// in flight when a user ended its Download. The pending removal is the
// Download's removal column, so a lost job is re-enqueued by housekeeping.

const clientCleanupAction = "client_cleanup"

const (
	// retentionKeptUnverified keeps NZBFast data whose library copy no longer
	// matches the import journal.
	retentionKeptUnverified = "data_kept_library_file_changed"
	cleanupRetry            = time.Minute
)

// cleanupAbsentGrace is how long an item whose add was never acknowledged is
// looked for before it is taken as never added.
var cleanupAbsentGrace = 2 * time.Minute

// usenetRemover is the part of the NZBFast client that removes items.
type usenetRemover interface {
	Remove(ctx context.Context, marker, knownID string, deleteData bool) (bool, error)
}

var _ usenetRemover = torrenttransport.MappedNZBFast{}

func (app *App) enqueueCleanup(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	// A TV job runs under the download's own fence and carries no item; a
	// season pack targets several items (D30).
	movie, err := tx.Catalog.Download.Query().Where(download.IDEQ(row.ID), downloadrow.NotTVDownload()).Exist(ctx)
	if err != nil {
		return err
	}
	var itemID int64
	if movie {
		if itemID, err = downloadrow.DownloadItemID(ctx, tx.Catalog, row.ID); err != nil {
			return err
		}
	}
	_, err = app.enqueue(ctx, tx, workArgs{Action: clientCleanupAction, ItemID: itemID, Target: row.ID,
		Owner: app.server.OwnerName, TorrentTarget: row.TorrentTarget}, 0)
	return err
}

// planUsenetCleanup records that a finished Download's NZBFast item is to be
// removed and schedules it. It does nothing for a torrent, or for a Download
// that never sent an add.
func (app *App) planUsenetCleanup(ctx context.Context, tx *store.Tx, id string, removal download.Removal) error {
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
	return app.enqueueCleanup(ctx, tx, updated)
}

// planImportedUsenetCleanup applies remove_completed (DLD-104).
func (app *App) planImportedUsenetCleanup(ctx context.Context, tx *store.Tx, id string) error {
	if app.keepCompleted {
		return nil
	}
	return app.planUsenetCleanup(ctx, tx, id, download.RemovalRemoveData)
}

// planFailedUsenetCleanup applies remove_failed and the failing policy's
// client disposition (DLD-058, DLD-104).
func (app *App) planFailedUsenetCleanup(ctx context.Context, tx *store.Tx, id, reason string) error {
	if app.keepFailed {
		return nil
	}
	options, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, id, reason)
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
	return app.planUsenetCleanup(ctx, tx, id, removal)
}

func (work attempt) cleanupClient(ctx context.Context) error {
	row, err := work.app.store.Catalog.Download.Get(ctx, work.job.Args.Target)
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
	remover, ok := work.app.downloader.(usenetRemover)
	if !ok {
		return river.JobSnooze(cleanupRetry)
	}
	deleteData := *row.Removal == download.RemovalRemoveData
	detail := removalDetail(deleteData)
	if deleteData && row.Phase == download.PhaseImported {
		// DLD-104: data goes only after the importer has placed it. Releasing
		// the source verifies the library file against the journal.
		switch err := work.releaseImportedSource(ctx, row); {
		case errors.Is(err, placement.ErrConflict):
			deleteData, detail = false, retentionKeptUnverified
		case err != nil:
			slog.WarnContext(ctx, "Could not verify an import before removing it from NZBFast", "download", row.ID, "error", err)
			return river.JobSnooze(cleanupRetry)
		}
	}
	if deleteData {
		for _, category := range []string{nzbfast.MovieCategory, nzbfast.TVCategory} {
			if work.overlapsLibrary(ctx, filepath.Join(work.app.downloadDir, category, row.ID)) {
				deleteData, detail = false, retentionKeptOutside
			}
		}
	}
	known := row.ClientID
	if known == "" {
		known = row.HeldClientID
	}
	found, err := remover.Remove(ctx, row.ID, known, deleteData)
	if err != nil {
		slog.WarnContext(ctx, "Could not remove a download from NZBFast", "download", row.ID, "error", err)
		return river.JobSnooze(cleanupRetry)
	}
	// An acknowledged item that is already gone counts as removed. One that
	// was never acknowledged may still be on its way.
	if !found && known == "" {
		if time.Since(work.job.CreatedAt) < cleanupAbsentGrace {
			return river.JobSnooze(observationDelay * 5)
		}
		return work.recordCleanup(ctx, row, func(update *ent.DownloadUpdateOne) {
			update.ClearRemoval().SetRetention(download.RetentionNone)
		})
	}
	return work.recordCleanup(ctx, row, func(update *ent.DownloadUpdateOne) {
		update.SetRetention(download.RetentionRemoved).SetDataDeleted(deleteData && found).SetRetentionDetail(detail)
	})
}

// recordCleanup writes the outcome of a removal and publishes it on the
// Download's own resource.
func (work attempt) recordCleanup(ctx context.Context, row *ent.Download, change func(*ent.DownloadUpdateOne)) error {
	return work.complete(ctx, func(tx *store.Tx) error {
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, change)
		if err != nil {
			return err
		}
		if work.job.Args.ItemID == 0 {
			return publishTVDownload(ctx, tx, updated, "updated")
		}
		return publishChange(ctx, tx, "activity", "download", row.ID, "updated", updated.Version)
	})
}

// releaseImportedSource runs the IMP-044 Clean step for an imported Usenet
// Download. It is idempotent with the release_source job.
func (work attempt) releaseImportedSource(ctx context.Context, row *ent.Download) error {
	catalog := work.app.store.Catalog
	if row.SourcePath == "" || row.LibraryPath == "" {
		return work.verifyImportedPack(ctx, row)
	}
	// The primary placement is on the Download, with any extra placements
	// journaled on its targets. Verify those before releasing the source.
	targets, err := catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(row.ID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomeImported), downloadtarget.LibraryPathNotNil()).All(ctx)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if target.RootFolderID == nil || target.LibraryPath == nil {
			return placement.ErrConflict
		}
		root, err := catalog.RootFolder.Get(ctx, *target.RootFolderID)
		if ent.IsNotFound(err) {
			return placement.ErrConflict
		}
		if err != nil {
			return err
		}
		if err := verifyCleanupPlacement(root, *target.LibraryPath, row.SizeBytes); err != nil {
			return err
		}
	}
	var root *ent.RootFolder
	if row.RootFolderID != nil {
		root, err = work.app.store.Catalog.RootFolder.Get(ctx, *row.RootFolderID)
	} else {
		work.app.rootMu.RLock()
		defer work.app.rootMu.RUnlock()
		root, err = defaultMovieRoot(ctx, work.app.store.Catalog)
	}
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	return work.app.files.ReleaseSource(placement.Effect{ID: row.ID, Source: filepath.FromSlash(row.SourcePath),
		Destination: filepath.FromSlash(row.LibraryPath), RootPath: root.Path, RootMarker: root.Marker,
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}})
}

func (work attempt) verifyImportedPack(ctx context.Context, row *ent.Download) error {
	// Season packs journal each placement separately. Check their files
	// again at cleanup, since a file can disappear after import commits.
	pack, err := row.QueryTvPack().Only(ctx)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	catalog := work.app.store.Catalog
	journal, err := readPackJournal(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		return placement.ErrConflict
	}
	root, err := catalog.RootFolder.Get(ctx, pack.RootFolderID)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	library, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := placement.VerifyMarker(library, root.Marker); err != nil {
		return err
	}
	for _, op := range journal {
		if !op.Cleaned || op.FileID == nil || op.RootMarker != root.Marker {
			return placement.ErrConflict
		}
		if err := placement.VerifyPublishedFile(library, filepath.FromSlash(op.LibraryPath), op.SizeBytes); err != nil {
			return err
		}
	}
	return nil
}

func verifyCleanupPlacement(root *ent.RootFolder, path string, size int64) error {
	library, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := placement.VerifyMarker(library, root.Marker); err != nil {
		return err
	}
	return placement.VerifyPublishedFile(library, filepath.FromSlash(path), size)
}

// findUnacknowledgedTorrent looks by marker for a torrent whose add was not
// acknowledged before a user ended its Download, and hands it to the seeding
// manager.
func (work attempt) findUnacknowledgedTorrent(ctx context.Context, row *ent.Download) error {
	done := func() error { return work.complete(ctx, func(*store.Tx) error { return nil }) }
	if row.ClientID != "" {
		return done()
	}
	connection, err := work.app.torrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != row.TorrentTarget {
		return river.JobSnooze(cleanupRetry)
	}
	if connection.Blackhole != nil {
		return done()
	}
	found, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Marker: row.ID})
	if err != nil {
		return river.JobSnooze(cleanupRetry)
	}
	match, ambiguous := found.Match("", row.ID)
	if match == nil || ambiguous {
		if time.Since(work.job.CreatedAt) < cleanupAbsentGrace {
			return river.JobSnooze(observationDelay * 5)
		}
		return done()
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, row.Version, row.Phase, row.Phase, func(update *ent.DownloadUpdateOne) {
			update.SetClientID(string(match.Ref)).SetRetention(download.RetentionSeeding).SetRetentionDetail(retentionSeeding)
		})
		if err != nil {
			return err
		}
		if err := publishChange(ctx, tx, "activity", "download", row.ID, "updated", updated.Version); err != nil {
			return err
		}
		return work.enqueueSeed(ctx, tx, updated, 0)
	})
}

// registerClientCleanup re-enqueues NZBFast removals whose job was lost.
func (app *App) registerClientCleanup(register func(string, time.Duration, func(context.Context) (housekeeping.Result, error)) error) error {
	return register("downloads.client_cleanup", 5*time.Minute, func(ctx context.Context) (housekeeping.Result, error) {
		err := app.store.Transact(ctx, func(tx *store.Tx) error {
			rows, err := tx.Catalog.Download.Query().Where(download.RetentionEQ(download.RetentionActive), download.RemovalNotNil(),
				download.Or(download.TorrentTargetIsNil(), download.TorrentTargetEQ("")),
				download.PhaseIn(downloadrow.DownloadTerminalPhases...)).All(ctx)
			if err != nil {
				return err
			}
			for _, row := range rows {
				if err := app.enqueueCleanup(ctx, tx, row); err != nil {
					return err
				}
			}
			return nil
		})
		return housekeeping.Result{}, err
	})
}
