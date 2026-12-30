package store

import (
	"context"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// TVFile is a catalog file linked to TV episode ItemSlots.
type TVFile struct {
	*ent.CatalogFile
	TitleSlotID int64
	// ItemSlotIDs and EpisodeIDs are ascending and parallel: the ItemSlot
	// of each linked episode item.
	ItemSlotIDs []int64
	EpisodeIDs  []int64
}

// IsTVFile matches catalog files linked to an episode item.
func IsTVFile() predicate.CatalogFile {
	return catalogfile.HasLinksWith(catalogfilelink.HasItemSlotWith(itemslot.HasItemWith(item.KindEQ(item.KindEpisode))))
}

// TVFiles returns the TV catalog files matching preds, ordered by path, with
// the episodes each is linked to.
func TVFiles(ctx context.Context, client *ent.Client, preds ...predicate.CatalogFile) ([]TVFile, error) {
	rows, err := client.CatalogFile.Query().Where(append(preds, IsTVFile())...).
		WithLinks(func(q *ent.CatalogFileLinkQuery) { q.WithItemSlot().Order(ent.Asc(catalogfilelink.FieldItemSlotID)) }).
		Order(ent.Asc(catalogfile.FieldPath), ent.Asc(catalogfile.FieldID)).All(ctx)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	out := make([]TVFile, 0, len(rows))
	for _, row := range rows {
		file := TVFile{CatalogFile: row}
		if row.TitleSlotID != nil {
			file.TitleSlotID = *row.TitleSlotID
		}
		for _, link := range row.Edges.Links {
			if link.Edges.ItemSlot != nil {
				file.ItemSlotIDs = append(file.ItemSlotIDs, link.ItemSlotID)
				file.EpisodeIDs = append(file.EpisodeIDs, link.Edges.ItemSlot.ItemID)
			}
		}
		out = append(out, file)
	}
	return out, nil
}

// TVPlacement is a TV TitleSlot in a root with every catalog episode of its
// series, for matching files on disk to episodes.
type TVPlacement struct {
	TitleSlot   *ent.TitleSlot
	SeriesTitle string
	SeriesYear  int
	SeriesType  title.SeriesType
	Episodes    []TVPlacementEpisode
}

// TVPlacementEpisode is a catalog episode and its ItemSlot in the
// placement, if one exists.
type TVPlacementEpisode struct {
	Item     *ent.Item
	Info     *ent.EpisodeInfo
	ItemSlot *ent.ItemSlot // nil without an ItemSlot
	// Covered reports a present file linked to the ItemSlot.
	Covered bool
}

// TVPlacements returns the TV TitleSlots in rootID matching preds, ordered
// by path, with their series episodes in canonical order.
func TVPlacements(ctx context.Context, client *ent.Client, rootID string, preds ...predicate.TitleSlot) ([]TVPlacement, error) {
	slots, err := client.TitleSlot.Query().Where(append(preds, titleslot.RootFolderIDEQ(rootID),
		titleslot.HasTitleWith(title.MediaKindEQ(title.MediaKindTv), title.EntityIDNotNil()))...).
		WithTitle().Order(ent.Asc(titleslot.FieldPath), ent.Asc(titleslot.FieldID)).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]TVPlacement, 0, len(slots))
	for _, slot := range slots {
		owner := slot.Edges.Title
		series, err := client.Entity.Get(ctx, *owner.EntityID)
		if err != nil {
			return nil, err
		}
		placement := TVPlacement{TitleSlot: slot, SeriesTitle: series.Title, SeriesType: title.SeriesTypeStandard}
		if series.Year != nil {
			placement.SeriesYear = *series.Year
		}
		if owner.SeriesType != nil {
			placement.SeriesType = *owner.SeriesType
		}
		episodes, err := client.Item.Query().Where(item.KindEQ(item.KindEpisode), item.CatalogStateNEQ(item.CatalogStateTombstoned),
			item.HasContainerWith(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series.ID))).
			WithEpisodeInfo().All(ctx)
		if err != nil {
			return nil, err
		}
		itemSlots, err := client.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(slot.ID)).All(ctx)
		if err != nil {
			return nil, err
		}
		byItem := make(map[int64]*ent.ItemSlot, len(itemSlots))
		ids := make([]int64, 0, len(itemSlots))
		for _, row := range itemSlots {
			byItem[row.ItemID] = row
			ids = append(ids, row.ID)
		}
		present, err := presentItemSlots(ctx, client, ids)
		if err != nil {
			return nil, err
		}
		for _, episode := range episodes {
			if episode.Edges.EpisodeInfo == nil {
				continue
			}
			row := TVPlacementEpisode{Item: episode, Info: episode.Edges.EpisodeInfo, ItemSlot: byItem[episode.ID]}
			row.Covered = row.ItemSlot != nil && slices.Contains(present, row.ItemSlot.ID)
			placement.Episodes = append(placement.Episodes, row)
		}
		slices.SortFunc(placement.Episodes, func(a, b TVPlacementEpisode) int {
			if a.Info.SeasonNumber != b.Info.SeasonNumber {
				return a.Info.SeasonNumber - b.Info.SeasonNumber
			}
			return a.Info.EpisodeNumber - b.Info.EpisodeNumber
		})
		out = append(out, placement)
	}
	return out, nil
}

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
func (tx *Tx) RecordTVFileInPlace(ctx context.Context, input TVFileInput) (*ent.CatalogFile, error) {
	placement, err := tx.Catalog.TitleSlot.Query().Where(titleslot.IDEQ(input.TitleSlotID), titleslot.RootFolderIDEQ(input.RootID)).
		WithTitle().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrTVImportTargetInvalid
	}
	if err != nil {
		return nil, err
	}
	owner := placement.Edges.Title
	ids := slices.Compact(slices.Sorted(slices.Values(input.EpisodeIDs)))
	if owner.MediaKind != title.MediaKindTv || owner.EntityID == nil || len(ids) == 0 {
		return nil, ErrTVImportTargetInvalid
	}
	found, err := tx.Catalog.Item.Query().Where(item.IDIn(ids...), item.KindEQ(item.KindEpisode),
		item.CatalogStateNEQ(item.CatalogStateTombstoned),
		item.HasContainerWith(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(*owner.EntityID))).Count(ctx)
	if err != nil {
		return nil, err
	}
	if found != len(ids) {
		return nil, ErrTVImportTargetInvalid
	}
	taken, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(input.RootID), catalogfile.PathEQ(input.Path)).Exist(ctx)
	if err != nil {
		return nil, err
	}
	if taken {
		return nil, ErrTVImportPathTaken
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
			return nil, ErrTVImportSlotCovered
		}
	}
	if err := tx.BeforeAvailabilityChange(ctx, AvailabilityImpact{Slot: placement.SlotDefinitionID, ItemIDs: ids}); err != nil {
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
func (tx *Tx) RefreshTVCoverage(ctx context.Context, itemSlotIDs ...int64) ([]*ent.ItemSlot, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(itemSlotIDs)))
	if len(ids) == 0 {
		return nil, nil
	}
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).All(ctx)
	if err != nil {
		return nil, err
	}
	present, err := presentItemSlots(ctx, tx.Catalog, ids)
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
		if err := tx.BeforeAvailabilityChange(ctx, AvailabilityImpact{Slot: slot.SlotDefinitionID, ItemIDs: []int64{slot.ItemID}}); err != nil {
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

// presentItemSlots returns the ItemSlots among ids that a present file is
// linked to.
func presentItemSlots(ctx context.Context, client *ent.Client, ids []int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	links, err := client.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(ids...),
		catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).All(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(links))
	for _, link := range links {
		out = append(out, link.ItemSlotID)
	}
	return out, nil
}
