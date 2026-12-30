package repo

import (
	"context"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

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
		present, err := catalogrow.PresentItemSlots(ctx, client, ids)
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
