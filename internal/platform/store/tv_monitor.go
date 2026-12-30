package store

import (
	"context"
	"errors"
	"io/fs"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

var (
	ErrTVEpisodeNotInSeries           = errors.New("episode does not belong to the series")
	ErrTVMonitoringRootUnavailable    = errors.New("a writable TV root folder is required")
	ErrTVMonitoringSlotUnavailable    = errors.New("the TV slot definition is unavailable")
	ErrTVMonitoringProfileUnavailable = errors.New("a TV quality profile for the slot is required")
	ErrTVMonitoringPathInvalid        = errors.New("the TV title path must be relative to its root")
)

// TVMonitoringInput identifies one episode and slot. The root, profile and
// path supply the bindings when that series does not yet have a TitleSlot.
type TVMonitoringInput struct {
	SeriesID         int64
	EpisodeID        int64
	QualityProfileID int64
	RootFolderID     string
	SlotDefinitionID string
	Path             string
	Monitored        bool
	// IntentRecorded says that the caller records the Intent for a new
	// placement itself, as a user request or a list entry. Otherwise a new
	// placement records a manual Intent (DOM-052, DOM-065).
	IntentRecorded bool
	// RequestedBy is the user who added the series by hand, if known.
	RequestedBy string
}

// SetTVEpisodeMonitoring changes only the ItemSlot's monitoring and version
// once its TitleSlot exists. An unmonitored episode without an ItemSlot does
// not acquire library rows. Callers can publish the change in this same Tx.
func (tx *Tx) SetTVEpisodeMonitoring(ctx context.Context, input TVMonitoringInput) (*ent.ItemSlot, bool, error) {
	catalog := tx.Catalog
	inSeries, err := catalog.Item.Query().Where(item.IDEQ(input.EpisodeID), item.KindEQ(item.KindEpisode), item.HasEpisodeInfo(),
		item.HasContainerWith(entity.KindEQ(entity.KindSeason),
			entity.HasParentWith(entity.KindEQ(entity.KindSeries), entity.IDEQ(input.SeriesID)))).Exist(ctx)
	if err != nil {
		return nil, false, err
	}
	if !inSeries {
		return nil, false, ErrTVEpisodeNotInSeries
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

	placement, err := tx.EnsureTVMonitoringTitleSlot(ctx, input)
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
func (tx *Tx) EnsureTVMonitoringTitleSlot(ctx context.Context, input TVMonitoringInput) (*ent.TitleSlot, error) {
	catalog := tx.Catalog
	placement, err := catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(input.SlotDefinitionID),
		titleslot.HasTitleWith(title.EntityIDEQ(input.SeriesID), title.MediaKindEQ(title.MediaKindTv))).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if placement != nil {
		input.RootFolderID, input.QualityProfileID, input.Path = placement.RootFolderID, placement.QualityProfileID, placement.Path
	}
	if err := tx.ValidateTVMonitoringBindings(ctx, input); err != nil {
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
				SetEntityID(input.SeriesID).SetSeriesType(newTVTitleSeriesType(nil)).Save(ctx)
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

// ValidateTVMonitoringBindings verifies the current root, path, slot and profile,
// including for idempotent monitoring operations that already have an ItemSlot.
func (tx *Tx) ValidateTVMonitoringBindings(ctx context.Context, input TVMonitoringInput) error {
	catalog := tx.Catalog
	if input.Path == "." || strings.ContainsAny(input.Path, "\\\x00") || !fs.ValidPath(input.Path) {
		return ErrTVMonitoringPathInvalid
	}
	root, err := catalog.RootFolder.Get(ctx, input.RootFolderID)
	if ent.IsNotFound(err) || err == nil && root.ReadOnly {
		return ErrTVMonitoringRootUnavailable
	}
	if err != nil {
		return err
	}
	if root.MediaKind != rootfolder.MediaKindTv {
		return ErrTVRootKindMismatch
	}
	if root.SlotDefinitionID != nil && *root.SlotDefinitionID != input.SlotDefinitionID {
		return ErrTVRootSlotMismatch
	}
	slot, err := catalog.SlotDefinition.Query().Where(slotdefinition.IDEQ(input.SlotDefinitionID),
		slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).Only(ctx)
	if ent.IsNotFound(err) {
		return ErrTVMonitoringSlotUnavailable
	}
	if err != nil {
		return err
	}
	compatible, err := catalog.QualityProfile.Query().Where(qualityprofile.IDEQ(input.QualityProfileID),
		qualityprofile.MediaKindEQ(qualityprofile.MediaKindTv), qualityprofile.FamilyEQ(qualityprofile.Family(slot.QualityFamily))).Exist(ctx)
	if err != nil {
		return err
	}
	if !compatible {
		return ErrTVMonitoringProfileUnavailable
	}
	return nil
}
