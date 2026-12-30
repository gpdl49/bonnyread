package catalog

import (
	"context"
	"errors"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

var (
	ErrTVImportTargetInvalid = errors.New("the TV item slot cannot receive an imported file")
	ErrTVImportSlotCovered   = errors.New("the TV item slot already has a file")
	ErrTVImportPathTaken     = errors.New("another library file is recorded at the journaled path")
	ErrCatalogFileMismatch   = errors.New("a library file's items must belong to one title and slot")
)

// CompleteTVImport is the Record step of a TV import. In the caller's Tx it
// records the journaled file, links it to the download's item slot, marks the
// slot covered and finishes the download, which releases the slot.
//
// It never reads or writes the library. The caller must first have verified
// that the placed file matches the journal. The destination comes only from
// the journal, so a series that has since moved to another root, or an episode
// that is no longer monitored, does not affect it.
//
// Refusals happen before any write, so the caller can record a blocked import
// in the same Tx. Roll back on any other error.
func CompleteTVImport(ctx context.Context, tx *store.Tx, id string, version int64, transfer store.FileTransfer) (*ent.Download, *ent.CatalogFile, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if err := store.CheckTVDownloadResumable(row); err != nil {
		return nil, nil, err
	}
	if row.Version != version {
		return nil, nil, store.ErrTVDownloadStale
	}
	if row.Phase != download.PhaseImporting {
		return nil, nil, store.ErrTVTransitionForbidden
	}
	slotID, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, row.ID)
	if err != nil {
		return nil, nil, err
	}
	// The importing phase guarantees a complete journal.
	file, err := recordTVFile(ctx, tx, store.TVDownloadJournal(row), transfer, slotID)
	if err != nil {
		return nil, nil, err
	}
	if err := downloadrow.ImportDownloadTarget(ctx, tx.Catalog, row.ID, slotID, file.ID); err != nil {
		return nil, nil, err
	}
	updated, err := finishTVImport(ctx, tx, id, version)
	if err != nil {
		return nil, nil, err
	}
	return updated, file, nil
}

// finishTVImport is the only transition to imported. Call it only from
// CompleteTVImport, in the Tx that records the library file.
func finishTVImport(ctx context.Context, tx *store.Tx, id string, version int64) (*ent.Download, error) {
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, id, version, download.PhaseImporting, download.PhaseImported, func(update *ent.DownloadUpdateOne) {
		update.Where(download.NzbURLNEQ("")).SetDetail("library_file_recorded")
	})
	if errors.Is(err, downloadrow.ErrDownloadMoved) {
		return nil, store.ErrTVDownloadStale
	}
	return updated, err
}

// recordTVFile records one present file and links it to each episode slot that
// it contains. A TV slot has at most one present file, which covers it fully.
func recordTVFile(ctx context.Context, tx *store.Tx, journal store.TVImportJournal, transfer store.FileTransfer, itemSlotIDs ...int64) (*ent.CatalogFile, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(itemSlotIDs)))
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).WithItem().
		WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithTitle() }).All(ctx)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 || len(slots) != len(ids) {
		return nil, ErrTVImportTargetInvalid
	}
	placement := slots[0].Edges.TitleSlot
	for _, slot := range slots {
		// One TitleSlot is one title and one slot definition.
		if slot.TitleSlotID != placement.ID || slot.SlotDefinitionID != placement.SlotDefinitionID {
			return nil, ErrCatalogFileMismatch
		}
		if placement.Edges.Title.MediaKind != title.MediaKindTv || slot.Edges.Item.Kind != item.KindEpisode ||
			slot.Edges.Item.CatalogState == item.CatalogStateTombstoned {
			return nil, ErrTVImportTargetInvalid
		}
		if slot.Coverage == itemslot.CoverageComplete {
			return nil, ErrTVImportSlotCovered
		}
	}
	taken, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(journal.RootFolderID), catalogfile.PathEQ(journal.LibraryPath)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, ErrTVImportPathTaken
	}

	episodes := make([]int64, 0, len(slots))
	for _, slot := range slots {
		episodes = append(episodes, slot.ItemID)
	}
	if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{Slot: placement.SlotDefinitionID, ItemIDs: episodes}); err != nil {
		return nil, err
	}

	// The conditional update also locks the slots, so it comes first.
	covered, err := tx.Catalog.ItemSlot.Update().Where(itemslot.IDIn(ids...), itemslot.CoverageNEQ(itemslot.CoverageComplete)).
		SetCoverage(itemslot.CoverageComplete).AddVersion(1).Save(ctx)
	if err != nil {
		return nil, err
	}
	if covered != len(ids) {
		return nil, ErrTVImportSlotCovered
	}
	create := tx.Catalog.CatalogFile.Create().SetRootFolderID(journal.RootFolderID).SetPath(journal.LibraryPath).
		SetTitleSlotID(placement.ID).SetSizeBytes(journal.SizeBytes).SetSha256(journal.SHA256)
	file, err := transfer.Apply(create).Save(ctx)
	if err != nil {
		return nil, err
	}
	links := make([]*ent.CatalogFileLinkCreate, len(ids))
	for i, id := range ids {
		links[i] = tx.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(id)
	}
	return file, tx.Catalog.CatalogFileLink.CreateBulk(links...).Exec(ctx)
}

// RecordTVPackPlacement commits the file and all its episode links with the
// placement progress. The caller holds the pack fence and has verified the
// placement, its current authority and its filesystem postconditions.
func RecordTVPackPlacement(ctx context.Context, tx *store.Tx, rootID string, op *ent.TVPackPlacement, transfer store.FileTransfer) error {
	file, err := recordTVFile(ctx, tx, store.TVImportJournal{
		RootFolderID: rootID, SourcePath: op.SourcePath, LibraryPath: op.LibraryPath,
		SHA256: op.Sha256, SizeBytes: op.SizeBytes,
	}, transfer, op.ItemSlotIds...)
	if err != nil {
		return err
	}
	return op.Update().SetFileID(file.ID).Exec(ctx)
}

// RecordTVTargetImport records the library file of a journaled extra TV
// target and imports the target, in the Tx of CompleteTVImport (EVL-090).
// The file shares the Download's source and content. Refusals
// (ErrTVImportTargetInvalid, ErrTVImportSlotCovered, ErrTVImportPathTaken)
// happen before any write.
func RecordTVTargetImport(ctx context.Context, tx *store.Tx, row *ent.Download, target *ent.DownloadTarget, transfer store.FileTransfer) (*ent.CatalogFile, error) {
	if target.RootFolderID == nil || target.LibraryPath == nil {
		return nil, store.ErrTVJournalRequired
	}
	journal := store.TVImportJournal{RootFolderID: *target.RootFolderID, SourcePath: row.SourcePath, LibraryPath: *target.LibraryPath,
		SHA256: row.Sha256, SizeBytes: row.SizeBytes}
	file, err := recordTVFile(ctx, tx, journal, transfer, target.ItemSlotID)
	if err != nil {
		return nil, err
	}
	return file, downloadrow.ImportDownloadTarget(ctx, tx.Catalog, row.ID, target.ItemSlotID, file.ID)
}
