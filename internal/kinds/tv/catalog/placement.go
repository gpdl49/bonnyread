package catalog

import (
	"context"
	"fmt"
	"io/fs"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

type TVTitleInput struct {
	SeriesID int64
	// SeriesType is the user's explicit choice. Without one the Title is
	// standard, even when the catalog suggests daily or anime (MET-021).
	SeriesType        *title.SeriesType
	UseSceneNumbering *bool
	IncludeSpecials   bool
}

func CreateTVTitle(ctx context.Context, db *store.Store, input TVTitleInput) (*ent.Title, error) {
	var libraryTitle *ent.Title
	err := db.Transact(ctx, func(tx *store.Tx) error {
		if _, err := tx.Catalog.SeriesInfo.Query().Where(seriesinfo.IDEQ(input.SeriesID),
			seriesinfo.HasEntityWith(entity.KindEQ(entity.KindSeries))).OnlyID(ctx); err != nil {
			return err
		}
		var err error
		libraryTitle, err = tx.Catalog.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).
			SetEntityID(input.SeriesID).SetSeriesType(catalogrow.NewTVTitleSeriesType(input.SeriesType)).SetNillableUseSceneNumbering(input.UseSceneNumbering).
			SetIncludeSpecials(input.IncludeSpecials).Save(ctx)
		if err != nil {
			return err
		}
		_, err = catalogrow.EnsureTitleIntent(ctx, tx.Catalog, libraryTitle, model.OriginManual, "", "")
		return err
	})
	if err != nil {
		return nil, err
	}
	return libraryTitle, nil
}

type TVTitleSlotInput struct {
	TitleID                int64
	SlotDefinitionID       string
	RootFolderID           string
	Path                   string
	QualityProfileID       int64
	DelayProfileOverrideID *int64
	PackPolicyOverride     map[string]any
	Monitored              *bool
	SeasonFolder           *bool
}

func CreateTVTitleSlot(ctx context.Context, db *store.Store, input TVTitleSlotInput) (*ent.TitleSlot, error) {
	if input.Path == "." || strings.ContainsAny(input.Path, "\\\x00") || !fs.ValidPath(input.Path) {
		return nil, fmt.Errorf("invalid root-relative title path %q", input.Path)
	}
	var titleSlot *ent.TitleSlot
	err := db.Transact(ctx, func(tx *store.Tx) error {
		_, err := tx.Catalog.Title.Query().Where(title.IDEQ(input.TitleID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
		if err != nil {
			return err
		}
		root, err := tx.Catalog.RootFolder.Get(ctx, input.RootFolderID)
		if err != nil {
			return err
		}
		if root.MediaKind != rootfolder.MediaKindTv {
			return store.ErrTVRootKindMismatch
		}
		if root.SlotDefinitionID != nil && *root.SlotDefinitionID != input.SlotDefinitionID {
			return store.ErrTVRootSlotMismatch
		}
		_, err = tx.Catalog.SlotDefinition.Query().Where(slotdefinition.IDEQ(input.SlotDefinitionID),
			slotdefinition.MediaKindEQ(slotdefinition.MediaKindTv)).Only(ctx)
		if err != nil {
			return err
		}
		titleSlot, err = tx.Catalog.TitleSlot.Create().SetTitleID(input.TitleID).SetRootFolder(root).
			SetSlotDefinitionID(input.SlotDefinitionID).SetPath(input.Path).SetQualityProfileID(input.QualityProfileID).
			SetNillableDelayProfileOverrideID(input.DelayProfileOverrideID).SetPackPolicyOverride(input.PackPolicyOverride).
			SetNillableMonitored(input.Monitored).
			SetNillableSeasonFolder(input.SeasonFolder).Save(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return titleSlot, nil
}

type TVSceneTitleInput struct {
	SeriesID    int64
	Title       string
	Source      alttitle.Source
	Usage       alttitle.Usage
	Language    *string
	SeasonScope int
}

func CreateTVSceneTitle(ctx context.Context, db *store.Store, input TVSceneTitleInput) (*ent.AltTitle, error) {
	if input.Source != alttitle.SourceXem && input.Source != alttitle.SourceSceneMapping {
		return nil, fmt.Errorf("invalid TV scene title source %q", input.Source)
	}
	var alt *ent.AltTitle
	err := db.Transact(ctx, func(tx *store.Tx) error {
		series, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(input.SeriesID), entity.KindEQ(entity.KindSeries)).Only(ctx)
		if err != nil {
			return err
		}
		alt, err = tx.Catalog.AltTitle.Create().SetEntity(series).SetTitle(input.Title).SetCleanTitle(catalogrow.CleanTitle(input.Title)).
			SetSource(input.Source).SetUsage(input.Usage).SetNillableLanguage(input.Language).SetSeasonScope(input.SeasonScope).Save(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return alt, nil
}
