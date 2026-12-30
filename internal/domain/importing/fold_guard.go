package importing

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackdownload"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

var ErrCatalogueFoldBusy = errors.New("an unfinished import or library mutation must finish before the catalogue can fold")

// CheckCatalogueFold runs under the same writer transaction as publishing an
// import plan. A committed journal can still be needed for recovery or undo.
// Keep its catalogue rows in place until the operation is settled.
func CheckCatalogueFold(ctx context.Context, tx *store.Tx, items, entities []int64) error {
	c := tx.Catalog
	affectedItems := item.Or(item.IDIn(items...), item.HasContainerWith(entity.Or(entity.IDIn(entities...), entity.ParentIDIn(entities...))))
	affectedTitles := titleslot.HasTitleWith(title.Or(title.ItemIDIn(items...), title.EntityIDIn(entities...)))
	affectedDownload := download.Or(download.HasTargetsWith(downloadtarget.HasItemWith(affectedItems)),
		download.HasTvPackWith(tvpackdownload.Or(tvpackdownload.SeasonIDIn(entities...),
			tvpackdownload.HasSeasonWith(entity.ParentIDIn(entities...)), tvpackdownload.HasTitleSlotWith(affectedTitles))))
	// A pack's whole-file mapping is a journal too. Even after the file
	// effects are cleaned, an active pack still needs those links to Finish.
	if busy, err := c.TVPackPlacement.Query().Where(tvpackplacement.HasDownloadWith(
		downloadrow.DownloadNonTerminal(), affectedDownload)).Exist(ctx); err != nil {
		return err
	} else if busy {
		return ErrCatalogueFoldBusy
	}
	ops, err := c.ImportOp.Query().Where(importop.StateNEQ(importop.StateDone)).All(ctx)
	if err != nil || len(ops) == 0 {
		return err
	}
	files, err := c.CatalogFile.Query().Where(catalogfile.Or(catalogfile.HasTitleSlotWith(affectedTitles),
		catalogfile.HasLinksWith(catalogfilelink.HasItemSlotWith(itemslot.HasItemWith(affectedItems))))).IDs(ctx)
	if err != nil {
		return err
	}
	owners := make([]string, 0, len(ops))
	for _, op := range ops {
		owners = append(owners, op.Owner)
	}
	busyOwners := map[string]bool{}
	terminalPacks := map[string]bool{}
	for batch := range slices.Chunk(owners, 200) {
		affected, err := c.Download.Query().Where(download.IDIn(batch...), affectedDownload).
			WithTvPack(func(q *ent.TVPackDownloadQuery) { q.Select(tvpackdownload.FieldID) }).All(ctx)
		if err != nil {
			return err
		}
		for _, row := range affected {
			busyOwners[row.ID] = true
			terminalPacks[row.ID] = row.Edges.TvPack != nil && downloadrow.DownloadTerminal(row.Phase)
		}
	}
	byFile := make(map[int64]bool, len(files))
	for _, id := range files {
		byFile[id] = true
	}
	for _, op := range ops {
		var plan ImportOpPlan
		if err := json.Unmarshal(op.Plan, &plan); err != nil {
			return err
		}
		if op.State == importop.StateFailed && len(plan.Moves) > 0 {
			continue // ExecuteLibraryMutation records Failed only after undo.
		}
		if terminalPacks[op.Owner] && (op.State == importop.StatePlanned || op.State == importop.StateFailed) {
			var evidence importOpEvidence
			if err := decodeImportEvidence(op, &evidence); err != nil {
				return err
			}
			// A permanently failed pack may leave unstarted or compensated
			// mappings. Those effects have no files left to publish or undo.
			if evidence.Attempt == uuid.Nil && evidence.Stage.Name == "" && len(evidence.Incomplete) == 0 && !evidence.Compensating {
				continue
			}
		}
		matched := busyOwners[op.Owner] || slices.Contains(items, plan.MovieID) ||
			slices.ContainsFunc(plan.Retire, func(row model.RetiredFile) bool { return byFile[row.FileID] }) ||
			slices.ContainsFunc(plan.Moves, func(row LibraryMove) bool { return byFile[row.FileID] })
		if matched {
			return ErrCatalogueFoldBusy
		}
	}
	return nil
}

// FenceDownloadVersion also guards the gap between reading the download
// outside the transaction and opening its durable placement journal.
func FenceDownloadVersion(fence ImportFence, id string, version int64) ImportFence {
	return func(ctx context.Context, tx *store.Tx) error {
		if err := fence(ctx, tx); err != nil {
			return err
		}
		row, err := tx.Catalog.Download.Get(ctx, id)
		if err != nil {
			return err
		}
		if row.Version != version {
			return downloadrow.ErrDownloadMoved
		}
		return nil
	}
}
