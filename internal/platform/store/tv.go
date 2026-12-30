package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

var (
	ErrTVRootKindMismatch = errors.New("root_kind_mismatch")
	ErrTVRootSlotMismatch = errors.New("root_slot_mismatch")
)

type TVSeriesInput = catalogrow.TVSeriesInput

func (store *Store) CreateTVSeries(ctx context.Context, input TVSeriesInput) (*ent.Entity, error) {
	var series *ent.Entity
	err := store.Transact(ctx, func(tx *Tx) (err error) {
		series, err = catalogrow.CreateTVSeries(ctx, tx.Catalog, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return series, nil
}

type TVSeasonInput = catalogrow.TVSeasonInput

func (store *Store) CreateTVSeason(ctx context.Context, input TVSeasonInput) (*ent.Entity, error) {
	var season *ent.Entity
	err := store.Transact(ctx, func(tx *Tx) error {
		series, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(input.SeriesID), entity.KindEQ(entity.KindSeries)).Only(ctx)
		if err != nil {
			return err
		}
		season, err = catalogrow.CreateTVSeason(ctx, tx.Catalog, series, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return season, nil
}

type TVEpisodeInput = catalogrow.TVEpisodeInput

func (store *Store) CreateTVEpisode(ctx context.Context, input TVEpisodeInput) (*ent.EpisodeInfo, error) {
	if input.TVDBAiring != nil {
		if input.ReleaseAt != nil {
			return nil, errors.New("TV episode has both a release instant and a TVDB airing schedule")
		}
		releaseAt, err := input.TVDBAiring.ReleaseAt(input.AirDate)
		if err != nil {
			return nil, err
		}
		input.ReleaseAt = releaseAt
	}
	var episode *ent.EpisodeInfo
	err := store.Transact(ctx, func(tx *Tx) error {
		season, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(input.SeasonID), entity.KindEQ(entity.KindSeason),
			entity.HasParentWith(entity.KindEQ(entity.KindSeries))).Only(ctx)
		if err != nil {
			return err
		}
		impact := AvailabilityImpact{Seasons: []AvailabilitySeason{{ID: season.ID, SeriesID: *season.ParentID, Specials: *season.Number == 0}}}
		if err := tx.BeforeAvailabilityChange(ctx, impact); err != nil {
			return err
		}
		episode, err = catalogrow.CreateTVEpisode(ctx, tx.Catalog, season, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return episode, nil
}

func (store *Store) TVSeriesByTVDBID(ctx context.Context, tvdbID int64) (*ent.Entity, error) {
	return store.Catalog.ExternalID.Query().Where(catalogrow.TVDBIdentity(entity.KindSeries.String(), tvdbID)).
		QueryEntity().Where(entity.KindEQ(entity.KindSeries)).Only(ctx)
}

func (store *Store) TVEpisodeByTVDBID(ctx context.Context, tvdbID int64) (*ent.EpisodeInfo, error) {
	return store.Catalog.ExternalID.Query().Where(catalogrow.TVDBIdentity(item.KindEpisode.String(), tvdbID)).
		QueryItem().Where(item.KindEQ(item.KindEpisode)).QueryEpisodeInfo().WithItem().Only(ctx)
}

func (store *Store) TVSeason(ctx context.Context, seriesID int64, number int) (*ent.Entity, error) {
	return store.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(seriesID), entity.NumberEQ(number),
		entity.HasParentWith(entity.KindEQ(entity.KindSeries))).Only(ctx)
}

type TVTitleInput struct {
	SeriesID int64
	// SeriesType is the user's explicit choice. Without one the Title is
	// standard, even when the catalog suggests daily or anime (MET-021).
	SeriesType        *title.SeriesType
	UseSceneNumbering *bool
	IncludeSpecials   bool
}

func (store *Store) CreateTVTitle(ctx context.Context, input TVTitleInput) (*ent.Title, error) {
	var libraryTitle *ent.Title
	err := store.Transact(ctx, func(tx *Tx) error {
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

func (store *Store) CreateTVTitleSlot(ctx context.Context, input TVTitleSlotInput) (*ent.TitleSlot, error) {
	if input.Path == "." || strings.ContainsAny(input.Path, "\\\x00") || !fs.ValidPath(input.Path) {
		return nil, fmt.Errorf("invalid root-relative title path %q", input.Path)
	}
	var titleSlot *ent.TitleSlot
	err := store.Transact(ctx, func(tx *Tx) error {
		_, err := tx.Catalog.Title.Query().Where(title.IDEQ(input.TitleID), title.MediaKindEQ(title.MediaKindTv)).Only(ctx)
		if err != nil {
			return err
		}
		root, err := tx.Catalog.RootFolder.Get(ctx, input.RootFolderID)
		if err != nil {
			return err
		}
		if root.MediaKind != rootfolder.MediaKindTv {
			return ErrTVRootKindMismatch
		}
		if root.SlotDefinitionID != nil && *root.SlotDefinitionID != input.SlotDefinitionID {
			return ErrTVRootSlotMismatch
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

// TVSeasonFolders returns the effective season folder setting for a TV TitleSlot.
func (store *Store) TVSeasonFolders(ctx context.Context, titleSlotID int64) (bool, error) {
	row, err := store.Catalog.TitleSlot.Query().Where(titleslot.IDEQ(titleSlotID),
		titleslot.HasTitleWith(title.MediaKindEQ(title.MediaKindTv))).WithSlotDefinition().Only(ctx)
	if err != nil {
		return false, err
	}
	if row.SeasonFolder != nil {
		return *row.SeasonFolder, nil
	}
	fallback := row.Edges.SlotDefinition.SeasonFolder
	return fallback == nil || *fallback, nil
}

type TVSceneTitleInput struct {
	SeriesID    int64
	Title       string
	Source      alttitle.Source
	Usage       alttitle.Usage
	Language    *string
	SeasonScope int
}

func (store *Store) CreateTVSceneTitle(ctx context.Context, input TVSceneTitleInput) (*ent.AltTitle, error) {
	if input.Source != alttitle.SourceXem && input.Source != alttitle.SourceSceneMapping {
		return nil, fmt.Errorf("invalid TV scene title source %q", input.Source)
	}
	var alt *ent.AltTitle
	err := store.Transact(ctx, func(tx *Tx) error {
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
