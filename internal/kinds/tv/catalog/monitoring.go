package catalog

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// SetTVEpisodeMonitoring changes only the ItemSlot's monitoring and version
// once its TitleSlot exists. An unmonitored episode without an ItemSlot does
// not acquire library rows. Callers can publish the change in this same Tx.
func SetTVEpisodeMonitoring(ctx context.Context, tx *store.Tx, input model.TVMonitoringInput) (*ent.ItemSlot, bool, error) {
	catalog := tx.Catalog
	inSeries, err := catalog.Item.Query().Where(item.IDEQ(input.EpisodeID), item.KindEQ(item.KindEpisode), item.HasEpisodeInfo(),
		item.HasContainerWith(entity.KindEQ(entity.KindSeason),
			entity.HasParentWith(entity.KindEQ(entity.KindSeries), entity.IDEQ(input.SeriesID)))).Exist(ctx)
	if err != nil {
		return nil, false, err
	}
	if !inSeries {
		return nil, false, model.ErrTVEpisodeNotInSeries
	}
	prior, err := catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(input.EpisodeID),
		itemslot.SlotDefinitionIDEQ(input.SlotDefinitionID)).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, false, err
	}
	if (prior != nil && prior.Monitored == input.Monitored) || (prior == nil && !input.Monitored) {
		return prior, false, nil
	}
	if !input.Monitored {
		// A broken placement cannot prevent an operator from disabling want.
		updated, err := prior.Update().SetMonitored(false).AddVersion(1).Save(ctx)
		return updated, err == nil, err
	}

	placement, err := EnsureTVMonitoringTitleSlot(ctx, tx, input)
	if err != nil {
		return nil, false, err
	}
	if prior != nil {
		updated, err := prior.Update().SetMonitored(true).AddVersion(1).Save(ctx)
		return updated, err == nil, err
	}
	created, err := catalog.ItemSlot.Create().SetItemID(input.EpisodeID).SetTitleSlot(placement).
		SetSlotDefinitionID(input.SlotDefinitionID).SetMonitored(true).Save(ctx)
	return created, err == nil, err
}

// EnsureTVMonitoringTitleSlot reuses the series placement or creates it from validated bindings.
func EnsureTVMonitoringTitleSlot(ctx context.Context, tx *store.Tx, input model.TVMonitoringInput) (*ent.TitleSlot, error) {
	catalog := tx.Catalog
	placement, err := catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(input.SlotDefinitionID),
		titleslot.HasTitleWith(title.EntityIDEQ(input.SeriesID), title.MediaKindEQ(title.MediaKindTv))).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if placement != nil {
		input.RootFolderID, input.QualityProfileID, input.Path = placement.RootFolderID, placement.QualityProfileID, placement.Path
	}
	if err := ValidateTVMonitoringBindings(ctx, tx, input); err != nil {
		return nil, err
	}
	if placement != nil {
		return placement, nil
	}

	libraryTitle, err := catalog.Title.Query().Where(title.EntityIDEQ(input.SeriesID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
	if ent.IsNotFound(err) {
		// Monitoring is not a series type choice, so the Title is standard
		// whatever the catalog suggests (MET-021).
		_, err = catalog.SeriesInfo.Query().Where(seriesinfo.IDEQ(input.SeriesID)).OnlyID(ctx)
		if err == nil {
			libraryTitle, err = catalog.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).
				SetEntityID(input.SeriesID).SetSeriesType(catalogrow.NewTVTitleSeriesType(nil)).Save(ctx)
		}
	}
	if err != nil {
		return nil, err
	}
	created, err := catalog.TitleSlot.Create().SetTitle(libraryTitle).SetRootFolderID(input.RootFolderID).
		SetSlotDefinitionID(input.SlotDefinitionID).SetPath(input.Path).SetQualityProfileID(input.QualityProfileID).Save(ctx)
	if err != nil || input.IntentRecorded {
		return created, err
	}
	if _, err := catalogrow.EnsureTitleIntent(ctx, tx.Catalog, libraryTitle, model.OriginManual, input.SlotDefinitionID, input.RequestedBy); err != nil {
		return nil, err
	}
	return created, nil
}
