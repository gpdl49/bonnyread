package store

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// ImportNotAnUpgrade is the detail of a Download that imported without
// placing a file because every target was not wanted (05-downloads.md
// DLD-086 step 4).
const ImportNotAnUpgrade = "not_an_upgrade"

// TargetSettlement is one target's outcome as the download lifecycle records
// it (DLD-086 step 3). Reason is the rejection code of a rejected target.
type TargetSettlement struct {
	TargetID int64
	Outcome  downloadtarget.Outcome
	Reason   string
}

// SettleDownloadTargets records the outcomes of a Download's pending
// targets. A target that is no longer pending keeps its outcome, so a replay
// never overwrites an imported target.
func (tx *Tx) SettleDownloadTargets(ctx context.Context, downloadID string, settled []TargetSettlement) error {
	for _, s := range settled {
		update := tx.Catalog.DownloadTarget.Update().Where(downloadtarget.IDEQ(s.TargetID),
			downloadtarget.DownloadIDEQ(downloadID), downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).SetOutcome(s.Outcome)
		if s.Outcome == downloadtarget.OutcomeRejected && s.Reason != "" {
			update.SetReason(s.Reason)
		} else {
			update.ClearReason()
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// FinishImportNotWanted moves an importing Download to imported with detail
// not_an_upgrade, as a compare-and-swap on version (DLD-043, DLD-086 step 4).
// The caller settles the targets in the same Tx.
func (tx *Tx) FinishImportNotWanted(ctx context.Context, id string, version int64) (*ent.Download, error) {
	return downloadrow.ChangeDownload(ctx, tx.Catalog, id, version, download.PhaseImporting, download.PhaseImported, func(update *ent.DownloadUpdateOne) {
		update.SetDetail(ImportNotAnUpgrade)
	})
}

// ExtraImportTargets returns a Download's pending targets other than its
// first, in id order (EVL-090). The first target's journal is the
// Download's own; each other target gets its own library file.
func ExtraImportTargets(ctx context.Context, client *ent.Client, downloadID string) ([]*ent.DownloadTarget, error) {
	first, err := downloadrow.DownloadItemSlot(ctx, client, downloadID)
	if err != nil {
		return nil, err
	}
	return client.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(downloadID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomePending), downloadtarget.ItemSlotIDNEQ(first)).
		Order(downloadtarget.ByID()).All(ctx)
}

// JournalDownloadTarget records the planned destination of a pending extra
// target before anything is placed (IMP-042, EVL-090). A journal is written
// once: a target that already has one keeps it, so a retry places the same
// file even if naming or the slot's root changed meanwhile. It returns the
// target as stored.
func (tx *Tx) JournalDownloadTarget(ctx context.Context, targetID int64, rootID, libraryPath string) (*ent.DownloadTarget, error) {
	if err := tx.Catalog.DownloadTarget.Update().Where(downloadtarget.IDEQ(targetID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomePending), downloadtarget.LibraryPathIsNil()).
		SetRootFolderID(rootID).SetLibraryPath(libraryPath).Exec(ctx); err != nil {
		return nil, err
	}
	return tx.Catalog.DownloadTarget.Get(ctx, targetID)
}

// RecordTVTargetImport records the library file of a journaled extra TV
// target and imports the target, in the Tx of CompleteTVImport (EVL-090).
// The file shares the Download's source and content. Refusals
// (ErrTVImportTargetInvalid, ErrTVImportSlotCovered, ErrTVImportPathTaken)
// happen before any write.
func (tx *Tx) RecordTVTargetImport(ctx context.Context, row *ent.Download, target *ent.DownloadTarget, transfer FileTransfer) (*ent.CatalogFile, error) {
	if target.RootFolderID == nil || target.LibraryPath == nil {
		return nil, ErrTVJournalRequired
	}
	journal := TVImportJournal{RootFolderID: *target.RootFolderID, SourcePath: row.SourcePath, LibraryPath: *target.LibraryPath,
		SHA256: row.Sha256, SizeBytes: row.SizeBytes}
	file, err := tx.recordTVFile(ctx, journal, transfer, target.ItemSlotID)
	if err != nil {
		return nil, err
	}
	return file, downloadrow.ImportDownloadTarget(ctx, tx.Catalog, row.ID, target.ItemSlotID, file.ID)
}
