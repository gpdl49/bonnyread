package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"errors"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// RetryTVImport returns a blocked or stranded import to importing under its
// existing journal and always advances the version. The caller must refuse a
// download that still has a live import job, and enqueue the new one, in this
// Tx.
func RetryTVImport(ctx context.Context, tx *store.Tx, id string, version int64) (*ent.Download, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := store.CheckTVDownloadResumable(row); err != nil {
		return nil, err
	}
	if row.Version != version {
		return nil, store.ErrTVDownloadStale
	}
	if row.Phase != download.PhaseImportBlocked && row.Phase != download.PhaseImporting {
		return nil, store.ErrTVTransitionForbidden
	}
	if row.RootFolderID == nil {
		return nil, store.ErrTVJournalRequired
	}
	// The import would only refuse these again.
	slotID, err := downloadrow.DownloadItemSlot(ctx, tx.Catalog, row.ID)
	if err != nil {
		return nil, err
	}
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDEQ(slotID)).WithItem().Only(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case slot.Edges.Item.CatalogState == item.CatalogStateTombstoned:
		return nil, ErrTVImportTargetInvalid
	case slot.Coverage == itemslot.CoverageComplete:
		// An upgrade is expected to find its original files in this slot.
		// Admit the retry only if the saved retire set still owns all of
		// that coverage.
		target, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(id),
			downloadtarget.ItemSlotIDEQ(slotID), downloadtarget.OutcomeEQ(downloadtarget.OutcomePending),
			downloadtarget.RetireNotNil()).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, ErrTVImportSlotCovered
		}
		if err != nil {
			return nil, err
		}
		present, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
			catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(slotID))).IDs(ctx)
		if err != nil {
			return nil, err
		}
		var planned []int64
		for _, file := range target.Retire {
			if !file.Extra {
				planned = append(planned, file.FileID)
			}
		}
		slices.Sort(present)
		slices.Sort(planned)
		if len(planned) == 0 || !slices.Equal(present, planned) {
			return nil, ErrTVImportSlotCovered
		}
	}
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, id, version, row.Phase, download.PhaseImporting, func(update *ent.DownloadUpdateOne) {
		update.Where(download.NzbURLNEQ("")).SetDetail("operator_retry")
	})
	if errors.Is(err, downloadrow.ErrDownloadMoved) {
		return nil, store.ErrTVDownloadStale
	}
	return updated, err
}
