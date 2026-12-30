package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"context"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// TVFileInput records a file found in place for episodes of one TV
// placement: by a rescan or a library import.
type TVFileInput struct {
	RootID      string
	Path        string
	SizeBytes   int64
	MtimeNs     int64
	FileKey     string
	Source      catalogfile.Source
	Transfer    catalogfile.Transfer
	CandidateID string
	TitleSlotID int64
	// EpisodeIDs are the episode items the file holds.
	EpisodeIDs []int64
}

// RecordTVFileInPlace records a present file found in place and links it to
// each episode. An episode without an ItemSlot in the placement gets an
// unmonitored one: finding a file never changes what is wanted (IMP-080).
// It refuses, before writing, episodes outside the placement's series and
// episodes that already have a present file (an upgrade conflict, IMP-079
// item 3). The linked ItemSlots become covered.
func RecordTVFileInPlace(ctx context.Context, tx *store.Tx, input TVFileInput) (*ent.CatalogFile, error) {
	placement, err := tx.Catalog.TitleSlot.Query().Where(titleslot.IDEQ(input.TitleSlotID), titleslot.RootFolderIDEQ(input.RootID)).
		WithTitle().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, store.ErrTVImportTargetInvalid
	}
	if err != nil {
		return nil, err
	}
	owner := placement.Edges.Title
	ids := slices.Compact(slices.Sorted(slices.Values(input.EpisodeIDs)))
	if owner.MediaKind != title.MediaKindTv || owner.EntityID == nil || len(ids) == 0 {
		return nil, store.ErrTVImportTargetInvalid
	}
	found, err := tx.Catalog.Item.Query().Where(item.IDIn(ids...), item.KindEQ(item.KindEpisode),
		item.CatalogStateNEQ(item.CatalogStateTombstoned),
		item.HasContainerWith(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(*owner.EntityID))).Count(ctx)
	if err != nil {
		return nil, err
	}
	if found != len(ids) {
		return nil, store.ErrTVImportTargetInvalid
	}
	taken, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(input.RootID), catalogfile.PathEQ(input.Path)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, store.ErrTVImportPathTaken
	}
	existing, err := tx.Catalog.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(placement.ID), itemslot.ItemIDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	slotIDs := make([]int64, 0, len(ids))
	have := map[int64]bool{}
	for _, row := range existing {
		have[row.ItemID] = true
		slotIDs = append(slotIDs, row.ID)
	}
	if len(slotIDs) != 0 {
		covered, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(slotIDs...),
			catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if covered {
			return nil, store.ErrTVImportSlotCovered
		}
	}
	if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{Slot: placement.SlotDefinitionID, ItemIDs: ids}); err != nil {
		return nil, err
	}
	for _, id := range ids {
		if have[id] {
			continue
		}
		created, err := tx.Catalog.ItemSlot.Create().SetItemID(id).SetTitleSlotID(placement.ID).
			SetSlotDefinitionID(placement.SlotDefinitionID).SetMonitored(false).Save(ctx)
		if err != nil {
			return nil, err
		}
		slotIDs = append(slotIDs, created.ID)
	}
	if _, err := tx.Catalog.ItemSlot.Update().Where(itemslot.IDIn(slotIDs...), itemslot.CoverageNEQ(itemslot.CoverageComplete)).
		SetCoverage(itemslot.CoverageComplete).AddVersion(1).Save(ctx); err != nil {
		return nil, err
	}
	create := tx.Catalog.CatalogFile.Create().SetRootFolderID(input.RootID).SetPath(input.Path).SetTitleSlotID(placement.ID).
		SetSizeBytes(input.SizeBytes).SetMtimeNs(input.MtimeNs).SetSource(input.Source)
	if input.FileKey != "" {
		create.SetFileKey(input.FileKey)
	}
	if input.Transfer != "" {
		create.SetTransfer(input.Transfer)
	}
	if input.CandidateID != "" {
		create.SetCandidateID(input.CandidateID)
	}
	file, err := create.Save(ctx)
	if err != nil {
		return nil, err
	}
	links := make([]*ent.CatalogFileLinkCreate, len(slotIDs))
	for i, id := range slotIDs {
		links[i] = tx.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(id)
	}
	return file, tx.Catalog.CatalogFileLink.CreateBulk(links...).Exec(ctx)
}

// RefreshTVCoverage re-derives the coverage of TV ItemSlots from their
// present files after a scan marked files missing, present or deleted: a
// slot is complete while a present file is linked to it and none otherwise.
// It never changes monitoring (IMP-080). Changed slots bump their version
// (DOM-047). It returns the ItemSlots whose coverage changed.
func RefreshTVCoverage(ctx context.Context, tx *store.Tx, itemSlotIDs ...int64) ([]*ent.ItemSlot, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(itemSlotIDs)))
	if len(ids) == 0 {
		return nil, nil
	}
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	present, err := catalogrow.PresentItemSlots(ctx, tx.Catalog, ids)
	if err != nil {
		return nil, err
	}
	var changed []*ent.ItemSlot
	for _, slot := range slots {
		want := itemslot.CoverageNone
		if slices.Contains(present, slot.ID) {
			want = itemslot.CoverageComplete
		}
		if slot.Coverage == want {
			continue
		}
		if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{Slot: slot.SlotDefinitionID, ItemIDs: []int64{slot.ItemID}}); err != nil {
			return nil, err
		}
		updated, err := slot.Update().SetCoverage(want).AddVersion(1).Save(ctx)
		if err != nil {
			return nil, err
		}
		changed = append(changed, updated)
	}
	return changed, nil
}
