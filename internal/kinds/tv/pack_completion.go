package tv

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

var ErrPackOwnership = errors.New("TV pack catalog ownership is incomplete")

func (work PackImportAttempt) Complete(ctx context.Context) error {
	work.app.runtime.Roots.RLock()
	defer work.app.runtime.Roots.RUnlock()
	catalog := work.app.store.Catalog
	row, err := downloadrow.ReadTVPack(ctx, catalog, work.Job.Args.GrabID)
	if err != nil {
		return err
	}
	if row.Phase != download.PhaseImported {
		if err := (PackEvidence{}).VerifyImportedPack(ctx, catalog, row); err != nil {
			if errors.Is(err, placement.ErrConflict) {
				return errors.Join(ErrPackOwnership, err)
			}
			return err
		}
	}
	return store.Complete(ctx, work.app.store, work.Fence, work.Job, func(tx *store.Tx) error {
		if err := work.keys.Check(ctx, tx.SQL); err != nil {
			return err
		}
		return work.Finish(ctx, tx)
	})
}

// finish runs under the catalog writer lock and the import attempt's fence.
// The journal proves which files this pack recorded. The live catalog must
// still link those files to exactly the authorized gains before claims go away.
func (work PackImportAttempt) Finish(ctx context.Context, tx *store.Tx) error {
	catalog := tx.Catalog
	row, err := downloadrow.ReadTVPack(ctx, catalog, work.Job.Args.GrabID)
	if err != nil {
		return err
	}
	if row.Version != work.Version {
		return store.ErrStaleClaim
	}
	if row.Phase == download.PhaseImported {
		return nil
	}
	pack := row.Edges.TvPack
	if err := CheckPackPayload(row); err != nil {
		return err
	}
	if !MatchesPackReservation(row) {
		return ErrPackOwnership
	}

	// Every target is a gain episode (D30); all must have been recorded.
	remaining := make(map[int64]bool)
	claimed := make([]int64, 0, len(row.Edges.Targets))
	for _, target := range row.Edges.Targets {
		if target.Outcome == downloadtarget.OutcomeRejected {
			continue
		}
		claimed = append(claimed, target.ItemSlotID)
		remaining[target.ItemSlotID] = true
	}
	if len(row.Edges.Targets) == 0 {
		return ErrPackOwnership
	}
	binding := catalog.TitleSlot.Query().Where(titleslot.IDEQ(pack.TitleSlotID))
	if !pack.OfferSnapshot.IdentityFolded {
		binding.Where(titleslot.RootFolderIDEQ(pack.RootFolderID), titleslot.PathEQ(pack.PlacementPath))
	}
	bound, err := binding.Exist(ctx)
	if err != nil {
		return err
	}
	if !bound {
		return ErrPackOwnership
	}
	root, err := catalog.RootFolder.Get(ctx, pack.RootFolderID)
	if err != nil {
		return err
	}
	if pack.OfferSnapshot.IdentityFolded && root.Path != pack.OfferSnapshot.RootPath {
		return ErrPackOwnership
	}
	journal, err := ReadPackJournal(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	fileOf := make(map[int64]int64, len(claimed))
	for _, op := range journal {
		if !op.Cleaned || op.FileID == nil || len(op.ItemSlotIds) == 0 || op.RootMarker == uuid.Nil ||
			op.RootMarker != root.Marker || !strings.HasPrefix(op.LibraryPath, pack.PlacementPath+"/") {
			return ErrPackOwnership
		}
		file, err := catalog.CatalogFile.Query().Where(catalogfile.IDEQ(*op.FileID)).
			WithLinks(func(q *ent.CatalogFileLinkQuery) { q.WithItemSlot() }).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrPackOwnership
		}
		if err != nil {
			return err
		}
		if file.RootFolderID != pack.RootFolderID || valueOf(file.TitleSlotID) != pack.TitleSlotID ||
			file.Path != op.LibraryPath || file.State != catalogfile.StatePresent ||
			valueOf(file.Sha256) != op.Sha256 || file.SizeBytes != op.SizeBytes ||
			len(file.Edges.Links) != len(op.ItemSlotIds) {
			return ErrPackOwnership
		}
		linked := make(map[int64]bool, len(file.Edges.Links))
		for _, link := range file.Edges.Links {
			slot := link.Edges.ItemSlot
			if slot == nil || slot.TitleSlotID != pack.TitleSlotID || slot.Coverage != itemslot.CoverageComplete {
				return ErrPackOwnership
			}
			linked[link.ItemSlotID] = true
		}
		for _, id := range op.ItemSlotIds {
			if !remaining[id] || !linked[id] {
				return ErrPackOwnership
			}
			delete(remaining, id)
			fileOf[id] = file.ID
		}
	}
	if len(remaining) != 0 {
		return ErrPackOwnership
	}

	updated, err := catalog.ItemSlot.Update().Where(itemslot.IDIn(claimed...), itemslot.TitleSlotIDEQ(pack.TitleSlotID)).
		AddVersion(1).Save(ctx)
	if err != nil {
		return err
	}
	if updated != len(claimed) {
		return ErrPackOwnership
	}
	// Each target is imported with the file recorded for its episode
	// (DLD-047), and the Download reaches imported through its
	// compare-and-swap (DLD-043).
	for _, target := range row.Edges.Targets {
		if target.Outcome == downloadtarget.OutcomeRejected {
			continue
		}
		if target.Outcome == downloadtarget.OutcomeImported && valueOf(target.MediaFileID) == fileOf[target.ItemSlotID] {
			continue
		}
		if err := catalog.DownloadTarget.UpdateOneID(target.ID).Where(downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).
			SetOutcome(downloadtarget.OutcomeImported).SetMediaFileID(fileOf[target.ItemSlotID]).Exec(ctx); err != nil {
			if ent.IsNotFound(err) {
				return ErrPackOwnership
			}
			return err
		}
	}
	files := make([]int64, 0, len(fileOf))
	for _, id := range fileOf {
		files = append(files, id)
	}
	slices.Sort(files)
	if err := catalog.CatalogFile.Update().Where(catalogfile.IDIn(slices.Compact(files)...), catalogfile.DownloadIDIsNil()).
		SetDownloadID(row.ID).Exec(ctx); err != nil {
		return err
	}
	imported, err := downloadrow.ChangeDownload(ctx, tx.Catalog, row.ID, work.Version, download.PhaseImporting, download.PhaseImported, func(update *ent.DownloadUpdateOne) {
		switch {
		case len(files) == 0:
			update.SetDetail("not_an_upgrade")
		case len(claimed) < len(row.Edges.Targets):
			update.SetDetail("partial_library_files_recorded")
		default:
			update.SetDetail("library_files_recorded")
		}
	})
	if err != nil {
		return err
	}
	if imported.TorrentTarget != "" {
		if err := work.app.startPackSeeding(ctx, tx, imported); err != nil {
			return err
		}
	}
	if err := PublishDownload(ctx, tx, imported, "updated"); err != nil {
		return err
	}
	if err := notifyPack(ctx, tx, imported.ID, contract.DownloadImported, ""); err != nil {
		return err
	}
	// NZBFast removal re-verifies every published file when it runs (DLD-104).
	if imported.TorrentTarget == "" && len(claimed) == len(row.Edges.Targets) {
		if err := work.app.ports.PlanImportedUsenetCleanup(ctx, tx, row.ID); err != nil {
			return err
		}
	}
	// The import changes what the episodes' holds would gain (EVL-079).
	return work.app.search.ResolveDownloadHolds(ctx, tx, row.ID)
}

func (app *Packs) startPackSeeding(ctx context.Context, tx *store.Tx, row *ent.Download) error {
	return workflow.StartSeeding(ctx, tx, row, func() string { return row.TorrentTarget },
		func(ctx context.Context, tx *store.Tx, row *ent.Download, delay time.Duration) error {
			return workflow.EnqueueSeed(ctx, tx, row, delay, app.search.owner, app.search.enqueue)
		})
}
