package tv

import (
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/riverqueue/river"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// Import places a journaled payload and records it. Placement is replayable:
// if the worker stops after the file is published, the next attempt verifies
// the published file against the journal and only records it.
//
// A copy can take many minutes, so it does not hold rootMu, which would stall
// every root folder request. That is safe only for the reserved TV root: it is
// created at startup, the root folder API changes movie roots alone, and that
// API refuses a movie root that overlaps or aliases it.
func (work *DownloadAttempt) Import(ctx context.Context) error {
	catalog := work.search.db.Catalog
	row, err := catalog.Download.Get(ctx, work.Job.Args.Target)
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
	slotID, err := downloadrow.DownloadItemSlot(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	slot, err := catalog.ItemSlot.Query().Where(itemslot.IDEQ(slotID)).WithItem().Only(ctx)
	if err != nil {
		return err
	}
	if slot.Edges.Item.CatalogState == item.CatalogStateTombstoned {
		return work.BlockImport(ctx, row, tvImportRefusal(tvcatalog.ErrTVImportTargetInvalid))
	}
	// A sample is excluded before the upgrade and duplicate checks (IMP-031).
	sample, err := work.tvSampleCheck(ctx, row, slot.Edges.Item)
	if err != nil {
		return err
	}
	switch {
	case sample.Wait:
		return work.snoozeTVImport(ctx, row, sample.Detail)
	case sample.Detail != "":
		return work.BlockImport(ctx, row, sample.Detail)
	}
	// A restart-time scan can mark a retired file missing. Reopen the
	// retire journal even when that scan changed the slot's coverage.
	upgrade, code, err := work.planUpgrade(ctx, row, slotID, row.ID)
	switch {
	case err != nil:
		return err
	case code != "":
		return work.BlockImport(ctx, row, string(code))
	case upgrade == nil && slot.Coverage == itemslot.CoverageComplete:
		return work.BlockImport(ctx, row, tvImportRefusal(tvcatalog.ErrTVImportSlotCovered))
	}

	// The importing phase guarantees a complete journal.
	root, err := catalog.RootFolder.Get(ctx, *row.RootFolderID)
	if err != nil {
		return err
	}
	if root.ID != MonitoringRootID || root.MediaKind != rootfolder.MediaKindTv {
		return work.BlockImport(ctx, row, PlanRefusal(ErrImportRoot))
	}
	if issue, _ := work.search.inspectRoot(root); issue != "" || root.ReadOnly {
		return work.retryTVImport(ctx, row, PlanRefusal(ErrImportRoot))
	}
	reserve, err := downloads.MinimumFreeBytes(ctx, catalog)
	if err != nil {
		return err
	}
	// Root changes replace the adoption registry and never modify it.
	work.roots.RLock()
	adoption := work.roots.Adoption()
	work.roots.RUnlock()
	mode := importing.ImportMode(row.TorrentTarget != "" || work.keepCompleted)
	effect := placement.Effect{
		ID: row.ID, Source: filepath.FromSlash(row.SourcePath), Destination: filepath.FromSlash(row.LibraryPath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256},
		BeforeCopy:  downloads.ImportSpaceCheck(work.ports.AvailableBytes, row.SizeBytes, reserve),
		Mode:        mode,
	}
	upgrade.Apply(ctx, root.ID, &effect)
	transfer, err := work.placeImport(ctx, row, root, adoption, effect, upgrade)
	switch {
	case errors.Is(err, downloads.ErrMinimumFreeSpace):
		return work.retryTVImport(ctx, row, downloads.ErrMinimumFreeSpace.Error())
	case errors.Is(err, placement.ErrRootMarkerMissing), errors.Is(err, placement.ErrRootMarkerMismatch):
		return work.retryTVImport(ctx, row, PlanRefusal(ErrImportRoot))
	case errors.Is(err, placement.ErrConflict):
		return work.BlockImport(ctx, row, tvImportRefusal(tvcatalog.ErrTVImportPathTaken))
	case err != nil:
		if detail := work.tvPayloadRefusal(ctx, row, root, err); detail != "" {
			return work.BlockImport(ctx, row, detail)
		}
		// Once River discards the job, ImportRecoveryWorker blocks the row.
		return err
	}
	// Each attached target gets its own file (EVL-090).
	placed, err := work.placeTVTargets(ctx, row, adoption, reserve)
	if err != nil {
		return err
	}
	// Probe the published file outside the catalog transaction. If the
	// process stops here, replay verifies placement and repeats discovery.
	var subtitles libraryscan.SubtitleObservation
	dir, unavailable := scanning.OpenScanRoot(root)
	if unavailable == "" {
		defer dir.Close()
		subtitles = work.ports.ObserveImportedSubtitles(ctx, root, dir, row.LibraryPath, row.SizeBytes)
	}
	if err := importing.PrepareRetired(ctx, catalog, upgrade); err != nil {
		return err
	}
	if err := importing.VerifyCommittedImportOps(ctx, work.search.db, work.checkFence, row.ID); err != nil {
		if errors.Is(err, placement.ErrConflict) {
			return work.BlockImport(ctx, row, tvImportRefusal(tvcatalog.ErrTVImportPathTaken))
		}
		return err
	}
	var refused string
	err = work.complete(ctx, func(tx *store.Tx) error {
		retired, retiredSlots, err := importing.RecordRetired(ctx, tx, upgrade, work.search.clock(), work.ports.FileDeletedNotice)
		if err != nil {
			return err
		}
		if len(retiredSlots) > 0 {
			if _, err := tvcatalog.RefreshTVCoverage(ctx, tx, retiredSlots...); err != nil {
				return err
			}
		}
		updated, file, err := tvcatalog.CompleteTVImport(ctx, tx, row.ID, row.Version, importing.FileTransfer(transfer))
		if detail := tvImportRefusal(err); detail != "" && upgrade != nil {
			// Roll back the retire set's Record and restore its files first.
			refused = detail
			return errTVUpgradeRefused
		} else if detail != "" {
			l, err := importing.DecideRefusal(ctx, tx.Catalog, row, detail)
			if err != nil {
				return err
			}
			return work.applyTVRefusal(ctx, tx, row, detail, l)
		}
		if err != nil {
			return err
		}
		if err := work.recordTVTargets(ctx, tx, row, updated, placed); err != nil {
			return err
		}
		if err := importing.NotifyImportCompleted(ctx, tx, updated, work.Job.Args.Requester, importing.ImportStatusImported, sample.Overrides...); err != nil {
			return err
		}
		if err := work.enqueueRetireClean(ctx, tx, 0, row.ID); err != nil {
			return err
		}
		if err := importing.NotifyUpgraded(ctx, tx, importing.UpgradeSubject(true, slot.ItemID, slot.SlotDefinitionID), updated, work.Job.Args.Requester, file, retired); err != nil {
			return err
		}
		if dir != nil {
			if err := libraryscan.RecordImportedSubtitles(ctx, tx, file, subtitles); err != nil {
				return err
			}
		}
		if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		if err := work.ports.EnqueueMetadata(ctx, tx, importing.TVWriteMetadataAction, 0, row.ID, work.Job.Args.Owner, root.ID); err != nil {
			return err
		}
		owner := work.Job.Args.Requester
		if len(retired) == 0 {
			if err := NotifyDownload(ctx, tx, contract.FileImported, updated, slot, owner, file); err != nil {
				return err
			}
		}
		if updated.TorrentTarget != "" {
			// An imported TV torrent goes to the seeding manager (DLD-095).
			if err := work.startSeeding(ctx, tx, updated); err != nil {
				return err
			}
		} else if err := work.ports.PlanImportedUsenetCleanup(ctx, tx, updated.ID); err != nil {
			return err
		}
		// The import changes what the episode's holds would gain (EVL-079).
		if err := work.search.ResolveDownloadHolds(ctx, tx, updated.ID); err != nil {
			return err
		}
		if err := importing.RecordImportOps(ctx, tx, row.ID); err != nil {
			return err
		}
		return NotifyDownload(ctx, tx, contract.DownloadImported, updated, slot, owner, nil)
	})
	if errors.Is(err, importing.ErrSharedRetirement) {
		if err := importing.RestoreSharedUpgrade(ctx, upgrade); err != nil {
			return err
		}
		return work.BlockImport(ctx, row, string(importpipeline.AlreadyImported))
	}
	if errors.Is(err, errTVUpgradeRefused) {
		if err := importing.RestoreUpgrade(upgrade); err != nil {
			return err
		}
		return work.BlockImport(ctx, row, refused)
	}
	return err
}

// errTVUpgradeRefused rolls back an upgrade's Record when CompleteTVImport
// refuses the new file.
var errTVUpgradeRefused = errors.New("the upgrade's new file was refused")

// tvImportRefusal returns the workflow detail for a refusal that a retry of
// the same journal cannot clear, or "" for any other result.
func tvImportRefusal(err error) string {
	switch {
	case errors.Is(err, tvcatalog.ErrTVImportTargetInvalid):
		return "episode_unavailable"
	case errors.Is(err, tvcatalog.ErrTVImportSlotCovered):
		return "episode_already_imported"
	case errors.Is(err, tvcatalog.ErrTVImportPathTaken):
		return "library_path_conflict"
	default:
		return ""
	}
}

// BlockImport stops an import for a refusal that waiting does not clear.
// The reason policy may fail the download or find it not wanted instead
// (DLD-086); a transient class still blocks here.
func (work *DownloadAttempt) BlockImport(ctx context.Context, row *ent.Download, detail string) error {
	return work.refuseTVImport(ctx, row, detail, false)
}

// retryTVImport waits for the library to become usable with the DLD-085
// backoff and blocks the import after a day, unless the reason policy gives
// the refusal another action.
func (work *DownloadAttempt) retryTVImport(ctx context.Context, row *ent.Download, detail string) error {
	return work.refuseTVImport(ctx, row, detail, true)
}

func (work *DownloadAttempt) refuseTVImport(ctx context.Context, row *ent.Download, detail string, retry bool) error {
	l, err := importing.DecideRefusal(ctx, work.search.db.Catalog, row, detail)
	if err != nil {
		return err
	}
	if retry && l.Next == importpipeline.NextRetry {
		return work.snoozeTVImport(ctx, row, detail)
	}
	return work.complete(ctx, func(tx *store.Tx) error {
		return work.applyTVRefusal(ctx, tx, row, detail, l)
	})
}

// applyTVRefusal records the lifecycle's step for a TV import refusal in the
// job's completion Tx (DLD-086). A retry cannot snooze inside a Tx, so it
// blocks.
func (work *DownloadAttempt) applyTVRefusal(ctx context.Context, tx *store.Tx, row *ent.Download, detail string, l importpipeline.Lifecycle) error {
	switch l.Next {
	case importpipeline.NextFail:
		if err := work.applyTV(ctx, tx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: detail}, "", 0); err != nil {
			return err
		}
		if err := importing.SettleTargets(ctx, tx, row.ID, l); err != nil {
			return err
		}
		return importing.NotifyImportRefused(ctx, tx, row, work.Job.Args.Requester, detail, importpipeline.NextFail)
	case importpipeline.NextImported:
		updated, err := work.finishNotWanted(ctx, tx, row, l)
		if err != nil {
			return err
		}
		if err := PublishDownload(ctx, tx, updated, "updated"); err != nil {
			return err
		}
		// The slot is covered, so the episode's holds gain nothing (EVL-079).
		return work.search.ResolveDownloadHolds(ctx, tx, updated.ID)
	default:
		if err := work.applyTV(ctx, tx, row, store.TVObservation{Phase: download.PhaseImportBlocked, Detail: detail}, "", 0); err != nil {
			return err
		}
		if row.Phase != download.PhaseImporting {
			return nil
		}
		return importing.NotifyImportRefused(ctx, tx, row, work.Job.Args.Requester, detail, importpipeline.NextBlocked)
	}
}

// snoozeTVImport snoozes the same job, because a running import is its own
// duplicate and could not enqueue a successor.
func (work *DownloadAttempt) snoozeTVImport(ctx context.Context, row *ent.Download, detail string) error {
	delay, ok := importpipeline.TransientDelay(time.Since(work.Job.CreatedAt))
	if !ok {
		return work.BlockImport(ctx, row, detail)
	}
	err := work.search.db.Transact(ctx, func(tx *store.Tx) error {
		if err := work.search.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow); err != nil {
			return err
		}
		return work.applyTV(ctx, tx, row, store.TVObservation{Phase: download.PhaseImporting, Detail: detail}, "", 0)
	})
	if err != nil {
		return err
	}
	return river.JobSnooze(delay)
}

// tvSampleCheck runs sample detection for an episode import: specials are
// never samples, and the expected runtime is the episode's, 0 when unknown.
func (work *DownloadAttempt) tvSampleCheck(ctx context.Context, row *ent.Download, episode *ent.Item) (importing.SampleVerdict, error) {
	info, err := work.search.db.Catalog.EpisodeInfo.Get(ctx, episode.ID)
	if err != nil && !ent.IsNotFound(err) {
		return importing.SampleVerdict{}, err
	}
	special := info != nil && info.SeasonNumber == 0
	runtime := 0
	if episode.RuntimeMin != nil {
		runtime = *episode.RuntimeMin
	}
	return work.ports.CheckSample(ctx, row, filepath.FromSlash(row.SourcePath), special, runtime)
}
