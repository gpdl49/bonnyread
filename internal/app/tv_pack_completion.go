package app

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrabtarget"
)

var errTVPackOwnership = errors.New("TV pack catalog ownership is incomplete")

func (work tvPackImportAttempt) complete(ctx context.Context) error {
	return store.Complete(ctx, work.app.store, work.fence, work.job, func(tx *store.Tx) error {
		if err := work.keys.Check(ctx, tx.SQL); err != nil {
			return err
		}
		return work.finish(ctx, tx)
	})
}

// finish runs under the catalog writer lock and the import attempt's fence.
// The journal proves which files this pack recorded. The live catalog must
// still link those files to exactly the authorized gains before claims go away.
func (work tvPackImportAttempt) finish(ctx context.Context, tx *store.Tx) error {
	catalog := tx.Catalog
	row, err := readTVPackReservation(ctx, catalog, work.job.Args.GrabID)
	if err != nil {
		return err
	}
	if row.Version != work.version {
		return store.ErrStaleClaim
	}
	if row.Phase == tvpackgrab.PhaseImported {
		return nil
	}
	if err := checkTVPackPayload(row); err != nil {
		return err
	}
	if !matchesPackReservation(row) {
		return errTVPackOwnership
	}

	remaining := make(map[int64]bool)
	claimed := make([]int64, 0, len(row.Edges.Targets))
	for _, target := range row.Edges.Targets {
		claimed = append(claimed, target.ItemSlotID)
		if target.Gain {
			remaining[target.ItemSlotID] = true
		}
	}
	if len(remaining) == 0 {
		return errTVPackOwnership
	}
	bound, err := catalog.TitleSlot.Query().Where(titleslot.IDEQ(row.TitleSlotID),
		titleslot.RootFolderIDEQ(row.RootFolderID), titleslot.PathEQ(row.PlacementPath)).Exist(ctx)
	if err != nil {
		return err
	}
	if !bound {
		return errTVPackOwnership
	}
	root, err := catalog.RootFolder.Get(ctx, row.RootFolderID)
	if err != nil {
		return err
	}
	journal, err := readPackJournal(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	for _, op := range journal {
		if !op.Cleaned || op.FileID == nil || len(op.ItemSlotIds) == 0 || op.RootMarker == uuid.Nil ||
			op.RootMarker != root.Marker || !strings.HasPrefix(op.LibraryPath, row.PlacementPath+"/") {
			return errTVPackOwnership
		}
		file, err := catalog.CatalogFile.Query().Where(catalogfile.IDEQ(*op.FileID)).
			WithLinks(func(q *ent.CatalogFileLinkQuery) { q.WithItemSlot() }).Only(ctx)
		if ent.IsNotFound(err) {
			return errTVPackOwnership
		}
		if err != nil {
			return err
		}
		if file.RootFolderID != row.RootFolderID || valueOf(file.TitleSlotID) != row.TitleSlotID ||
			file.Path != op.LibraryPath || file.State != catalogfile.StatePresent ||
			valueOf(file.Sha256) != op.Sha256 || file.SizeBytes != op.SizeBytes ||
			len(file.Edges.Links) != len(op.ItemSlotIds) {
			return errTVPackOwnership
		}
		linked := make(map[int64]bool, len(file.Edges.Links))
		for _, link := range file.Edges.Links {
			slot := link.Edges.ItemSlot
			if slot == nil || slot.TitleSlotID != row.TitleSlotID || slot.Coverage != itemslot.CoverageComplete {
				return errTVPackOwnership
			}
			linked[link.ItemSlotID] = true
		}
		for _, id := range op.ItemSlotIds {
			if !remaining[id] || !linked[id] {
				return errTVPackOwnership
			}
			delete(remaining, id)
		}
	}
	if len(remaining) != 0 {
		return errTVPackOwnership
	}

	updated, err := catalog.ItemSlot.Update().Where(itemslot.IDIn(claimed...), itemslot.TitleSlotIDEQ(row.TitleSlotID)).
		AddVersion(1).Save(ctx)
	if err != nil {
		return err
	}
	if updated != len(claimed) {
		return errTVPackOwnership
	}
	if err := catalog.TVPackGrab.UpdateOneID(row.ID).Where(tvpackgrab.VersionEQ(work.version), tvpackgrab.PhaseEQ(tvpackgrab.PhasePayloadReady)).
		SetPhase(tvpackgrab.PhaseImported).SetDetail("library_files_recorded").AddVersion(1).Exec(ctx); err != nil {
		return err
	}
	deleted, err := catalog.TVPackGrabTarget.Delete().Where(tvpackgrabtarget.GrabIDEQ(row.ID)).Exec(ctx)
	if err != nil {
		return err
	}
	if deleted != len(claimed) {
		return errTVPackOwnership
	}
	return nil
}
