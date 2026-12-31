package tv

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/kinds/tv/importplan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const packMixedGain = "PackFileIncludesNonGainEpisode"

type packUpgradeRefusal string

func (r packUpgradeRefusal) Error() string { return string(r) }

func (view *PackImportSnapshot) retirement(ctx context.Context, catalog *ent.Client, slots []int64) ([]*ent.CatalogFile, error) {
	var ids []int64
	var refusal packUpgradeRefusal
	refused := 0
	for _, slot := range slots {
		if reason := view.refused[slot]; reason != "" {
			refusal = packUpgradeRefusal(reason)
			refused++
		}
		ids = append(ids, view.replaces[slot]...)
	}
	if refused > 0 {
		if refused < len(slots) {
			return nil, packUpgradeRefusal(packMixedGain)
		}
		return nil, refusal
	}
	ids = slices.Compact(slices.Sorted(slices.Values(ids)))
	// All links must be replaced in the same Record transaction.
	shared, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDIn(ids...),
		catalogfilelink.ItemSlotIDNotIn(slots...)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if shared {
		return nil, packUpgradeRefusal(evaluate.SameItems)
	}
	return catalog.CatalogFile.Query().Where(catalogfile.IDIn(ids...)).Order(catalogfile.ByID()).All(ctx)
}

func packRetireMatches(files []*ent.CatalogFile, retired []model.RetiredFile) bool {
	if len(files) != len(slices.DeleteFunc(slices.Clone(retired), func(f model.RetiredFile) bool { return f.Extra })) {
		return false
	}
	for _, file := range files {
		if !slices.ContainsFunc(retired, func(f model.RetiredFile) bool {
			return !f.Extra && f.FileID == file.ID && f.RootID == file.RootFolderID &&
				f.RelPath == filepath.ToSlash(file.Path) && f.SizeBytes == file.SizeBytes
		}) {
			return false
		}
	}
	return true
}

func (view *PackImportSnapshot) recordSkip(ctx context.Context, tx *store.Tx, downloadID string, slots []int64, refusal packUpgradeRefusal) error {
	for _, slot := range slots {
		reason := view.refused[slot]
		if reason == "" {
			reason = string(refusal)
		}
		if err := tx.Catalog.DownloadTarget.Update().Where(downloadtarget.DownloadIDEQ(downloadID),
			downloadtarget.ItemSlotIDEQ(slot), downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).
			SetOutcome(downloadtarget.OutcomeRejected).SetReason(reason).ClearRetire().Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func packRetireTarget(ctx context.Context, catalog *ent.Client, op *ent.TVPackPlacement) (*ent.DownloadTarget, error) {
	if len(op.ItemSlotIds) == 0 {
		return nil, ErrPackStale
	}
	return catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(op.DownloadID),
		downloadtarget.ItemSlotIDEQ(op.ItemSlotIds[0])).Only(ctx)
}

func (view *PackImportSnapshot) packPlacementSlots(episodes []tvimportplan.EpisodeRef) []int64 {
	ids := make([]int64, 0, len(episodes))
	for _, ep := range episodes {
		ids = append(ids, view.gains[ep.ItemID].ID)
	}
	return ids
}

func packReplaces(rootID, path string, retired []model.RetiredFile) bool {
	return slices.ContainsFunc(retired, func(file model.RetiredFile) bool {
		return file.RootID == rootID && file.RelPath == filepath.ToSlash(path)
	})
}

func (work PackImportAttempt) skipPlacement(ctx context.Context, row *ent.Download, op *ent.TVPackPlacement, refusal packUpgradeRefusal) error {
	if err := work.undoPendingPack(ctx, row, []*ent.TVPackPlacement{op}); err != nil {
		return err
	}
	return work.Transact(ctx, func(tx *store.Tx, row *ent.Download, view *PackImportSnapshot) error {
		current, err := packOperation(ctx, tx, row, view, op.ID)
		if err != nil {
			return err
		}
		if current.FileID != nil {
			return store.ErrStaleClaim
		}
		if err := view.recordSkip(ctx, tx, row.ID, op.ItemSlotIds, refusal); err != nil {
			return err
		}
		if err := importing.DropUndonePackImportOp(ctx, tx, row.ID, packEffectID(current)); err != nil {
			return err
		}
		return tx.Catalog.TVPackPlacement.DeleteOneID(op.ID).Exec(ctx)
	})
}

type packReplacement struct {
	RootID    string `json:"rootId"`
	Path      string `json:"path"`
	Quality   string `json:"quality"`
	NewRootID string `json:"newRootId"`
	NewPath   string `json:"newPath"`
}

type packUpgradeHistory struct {
	ItemID       string            `json:"itemId"`
	ItemSlotID   int64             `json:"itemSlotId"`
	Slot         string            `json:"slot"`
	Replacements []packReplacement `json:"replacements"`
}

func recordPackUpgrade(ctx context.Context, tx *store.Tx, row *ent.Download, snapshot *PackImportSnapshot, op *ent.TVPackPlacement, retired []model.RetiredFile) error {
	for _, target := range row.Edges.Targets {
		slotID := target.ItemSlotID
		if !slices.Contains(op.ItemSlotIds, slotID) || len(snapshot.replaces[slotID]) == 0 {
			continue
		}
		history := packUpgradeHistory{ItemID: strconv.FormatInt(target.ItemID, 10), ItemSlotID: slotID, Slot: target.SlotDefinitionID}
		for _, file := range retired {
			if !file.Extra && slices.Contains(snapshot.replaces[slotID], file.FileID) {
				history.Replacements = append(history.Replacements, packReplacement{
					RootID: file.RootID, Path: file.RelPath, Quality: snapshot.oldQuality[file.FileID],
					NewRootID: snapshot.root.ID, NewPath: op.LibraryPath,
				})
			}
		}
		data, err := json.Marshal(history)
		if err != nil {
			return err
		}
		if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(op.DownloadID).SetType(downloads.TargetUpgradedEvent).SetDetail(strconv.FormatInt(target.ID, 10)).SetData(data).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}
