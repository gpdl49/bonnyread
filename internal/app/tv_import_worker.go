package app

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/notify/contract"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/rootfolder"
)

// importTV places a journaled payload and records it. Placement is replayable:
// if the worker stops after the file is published, the next attempt verifies
// the published file against the journal and only records it.
//
// A copy can take many minutes, so it does not hold rootMu, which would stall
// every root folder request. That is safe only for the reserved TV root: it is
// created at startup, the root folder API changes movie roots alone, and that
// API refuses a movie root that overlaps or aliases it.
func (work attempt) importTV(ctx context.Context) error {
	catalog := work.app.store.Catalog
	row, err := catalog.Download.Get(ctx, work.job.Args.Target)
	if ent.IsNotFound(err) {
		return river.JobCancel(errors.New("TV download no longer exists"))
	}
	if err != nil {
		return err
	}
	// A restored journal describes another installation's files, so this check
	// comes before any root is opened.
	if err := store.CheckTVDownloadResumable(row); err != nil {
		return river.JobCancel(err)
	}
	if row.Phase != download.PhaseImporting {
		return work.complete(ctx, func(*store.Tx) error { return nil })
	}
	// CompleteTVImport repeats these checks in its Tx. Checking first avoids
	// placing a file that the catalog would then refuse.
	slotID, err := store.DownloadItemSlot(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	slot, err := catalog.ItemSlot.Query().Where(itemslot.IDEQ(slotID)).WithItem().Only(ctx)
	if err != nil {
		return err
	}
	switch {
	case slot.Edges.Item.CatalogState == item.CatalogStateTombstoned:
		return work.blockTVImport(ctx, row, tvImportRefusal(store.ErrTVImportTargetInvalid))
	case slot.Coverage == itemslot.CoverageComplete:
		return work.blockTVImport(ctx, row, tvImportRefusal(store.ErrTVImportSlotCovered))
	}

	// The importing phase guarantees a complete journal.
	root, err := catalog.RootFolder.Get(ctx, *row.RootFolderID)
	if err != nil {
		return err
	}
	if root.ID != tvMonitoringRootID || root.MediaKind != rootfolder.MediaKindTv {
		return work.blockTVImport(ctx, row, tvPlanRefusal(errTVImportRoot))
	}
	if issue, _ := inspectRoot(root); issue != "" || root.ReadOnly {
		return work.retryTVImport(ctx, row, tvPlanRefusal(errTVImportRoot))
	}
	reserve, err := minimumFreeBytes(ctx, catalog)
	if err != nil {
		return err
	}
	// Root changes replace the adoption registry and never modify it.
	work.app.rootMu.RLock()
	adoption := work.app.adoption
	work.app.rootMu.RUnlock()
	mode := importMode(false)
	transfer, err := work.placeImport(ctx, root, adoption, placement.Effect{
		ID: row.ID, Source: filepath.FromSlash(row.SourcePath), Destination: filepath.FromSlash(row.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256},
		BeforeCopy:  importSpaceCheck(availableDirectoryBytes, row.SizeBytes, reserve),
		Mode:        mode,
	})
	switch {
	case errors.Is(err, errMinimumFreeSpace):
		return work.retryTVImport(ctx, row, errMinimumFreeSpace.Error())
	case errors.Is(err, placement.ErrRootMarkerMissing), errors.Is(err, placement.ErrRootMarkerMismatch):
		return work.retryTVImport(ctx, row, tvPlanRefusal(errTVImportRoot))
	case errors.Is(err, placement.ErrConflict):
		return work.blockTVImport(ctx, row, tvImportRefusal(store.ErrTVImportPathTaken))
	case err != nil:
		if detail := work.tvPayloadRefusal(ctx, row, root, err); detail != "" {
			return work.blockTVImport(ctx, row, detail)
		}
		// Once River discards the job, tvImportRecoveryWorker blocks the row.
		return err
	}
	// Probe the published file outside the catalog transaction. If the
	// process stops here, replay verifies placement and repeats discovery.
	var subtitles catalogSubtitleObservation
	dir, unavailable := openScanRoot(root)
	if unavailable == "" {
		defer dir.Close()
		subtitles = work.app.observeImportedSubtitles(ctx, root, dir, row.LibraryPath, row.SizeBytes)
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		updated, file, err := tx.CompleteTVImport(ctx, row.ID, row.Version, fileTransfer(transfer))
		if detail := tvImportRefusal(err); detail != "" {
			return work.applyTV(ctx, tx, row, store.TVObservation{Phase: download.PhaseImportBlocked, Detail: detail}, "", 0)
		}
		if err != nil {
			return err
		}
		if dir != nil {
			if err := applyCatalogSubtitles(ctx, tx, dir, file, subtitles, false); err != nil {
				return err
			}
		}
		if err := publishTVDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		if err := work.enqueueRelease(ctx, tx, mode, tvReleaseSourceAction, 0, row.ID, root.ID); err != nil {
			return err
		}
		if err := work.app.enqueueMetadata(ctx, tx, tvWriteMetadataAction, 0, row.ID, work.job.Args.Owner, root.ID); err != nil {
			return err
		}
		owner := work.job.Args.Requester
		if err := notifyTVDownload(ctx, tx, contract.FileImported, updated, slot, owner, file); err != nil {
			return err
		}
		if updated.TorrentTarget != "" {
			// An imported TV torrent goes to the seeding manager (DLD-095).
			if err := work.startSeeding(ctx, tx, updated); err != nil {
				return err
			}
		} else if err := work.app.planImportedUsenetCleanup(ctx, tx, updated.ID); err != nil {
			return err
		}
		// The import changes what the episode's holds would gain (EVL-079).
		if err := work.app.resolveDownloadHolds(ctx, tx, updated.ID); err != nil {
			return err
		}
		return notifyTVDownload(ctx, tx, contract.DownloadImported, updated, slot, owner, nil)
	})
}

// tvImportRefusal returns the workflow detail for a refusal that a retry of
// the same journal cannot clear, or "" for any other result.
func tvImportRefusal(err error) string {
	switch {
	case errors.Is(err, store.ErrTVImportTargetInvalid):
		return "episode_unavailable"
	case errors.Is(err, store.ErrTVImportSlotCovered):
		return "episode_already_imported"
	case errors.Is(err, store.ErrTVImportPathTaken):
		return "library_path_conflict"
	default:
		return ""
	}
}

func (work attempt) blockTVImport(ctx context.Context, row *ent.Download, detail string) error {
	return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseImportBlocked, Detail: detail}, "", 0)
}

// retryTVImport waits for the library to become usable and blocks the import
// after a day. It snoozes the same job, because a running import is its own
// duplicate and could not enqueue a successor.
func (work attempt) retryTVImport(ctx context.Context, row *ent.Download, detail string) error {
	delay, ok := importRetryDelay(time.Since(work.job.CreatedAt))
	if !ok {
		return work.blockTVImport(ctx, row, detail)
	}
	err := work.app.store.Transact(ctx, func(tx *store.Tx) error {
		if err := work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow); err != nil {
			return err
		}
		return work.applyTV(ctx, tx, row, store.TVObservation{Phase: download.PhaseImporting, Detail: detail}, "", 0)
	})
	if err != nil {
		return err
	}
	return river.JobSnooze(delay)
}
