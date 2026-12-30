package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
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

type TVSeriesInput struct {
	TVDBID              int64
	Title               string
	SortTitle           string
	Status              entity.Status
	Year                *int
	OriginalLanguage    string
	SuggestedSeriesType seriesinfo.SuggestedSeriesType
	// SuggestedSeriesTypeOrigin marks a seeded suggestion (MET-031).
	SuggestedSeriesTypeOrigin *seriesinfo.SuggestedSeriesTypeOrigin
}

func (store *Store) CreateTVSeries(ctx context.Context, input TVSeriesInput) (*ent.Entity, error) {
	var series *ent.Entity
	err := store.Transact(ctx, func(tx *Tx) (err error) {
		series, err = createTVSeries(ctx, tx, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return series, nil
}

func createTVSeries(ctx context.Context, tx *Tx, input TVSeriesInput) (*ent.Entity, error) {
	sortTitle := input.SortTitle
	if sortTitle == "" {
		sortTitle = input.Title
	}
	row := tx.Catalog.Entity.Create().SetKind(entity.KindSeries).SetTitle(input.Title).
		SetSortTitle(sortTitle).SetCleanTitle(cleanTVTitle(input.Title)).
		SetCatalogState(entity.CatalogStateComplete).SetNillableYear(input.Year)
	if input.Status != "" {
		row.SetStatus(input.Status)
	}
	series, err := row.Save(ctx)
	if err != nil {
		return nil, err
	}
	if err := createTVExternalID(ctx, tx.Catalog.ExternalID.Create().SetEntityID(series.ID), entity.KindSeries.String(), input.TVDBID); err != nil {
		return nil, err
	}
	// The entity edge sets the shared id. PostgreSQL rejects a second SetID.
	info := tx.Catalog.SeriesInfo.Create().SetEntity(series).SetOriginalLanguage(input.OriginalLanguage)
	if input.SuggestedSeriesType != "" {
		info.SetSuggestedSeriesType(input.SuggestedSeriesType)
	}
	info.SetNillableSuggestedSeriesTypeOrigin(input.SuggestedSeriesTypeOrigin)
	return series, info.Exec(ctx)
}

type TVSeasonInput struct {
	SeriesID int64
	TVDBID   int64
	Number   int
	Title    string
}

func (store *Store) CreateTVSeason(ctx context.Context, input TVSeasonInput) (*ent.Entity, error) {
	var season *ent.Entity
	err := store.Transact(ctx, func(tx *Tx) error {
		series, err := tx.Catalog.Entity.Query().Where(entity.IDEQ(input.SeriesID), entity.KindEQ(entity.KindSeries)).Only(ctx)
		if err != nil {
			return err
		}
		season, err = createTVSeason(ctx, tx, series, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return season, nil
}

// createTVSeason requires a series row read or created in tx.
func createTVSeason(ctx context.Context, tx *Tx, series *ent.Entity, input TVSeasonInput) (*ent.Entity, error) {
	season, err := tx.Catalog.Entity.Create().SetKind(entity.KindSeason).SetParent(series).
		SetNumber(input.Number).SetTitle(input.Title).SetSortTitle(input.Title).
		SetCleanTitle(cleanTVTitle(input.Title)).SetCatalogState(entity.CatalogStateComplete).Save(ctx)
	if err != nil {
		return nil, err
	}
	return season, createTVExternalID(ctx, tx.Catalog.ExternalID.Create().SetEntityID(season.ID), entity.KindSeason.String(), input.TVDBID)
}

// EpisodeAiring resolves a local episode date using the source's airing rules.
type EpisodeAiring interface {
	ReleaseAt(*string) (*time.Time, error)
}

type TVEpisodeInput struct {
	SeasonID           int64
	TVDBID             int64
	Title              string
	EpisodeNumber      int
	AbsoluteNumber     *int
	AirDate            *string
	ReleaseAt          *time.Time
	TVDBAiring         EpisodeAiring
	RuntimeMin         *int
	SceneSeason        *int
	SceneEpisode       *int
	SceneAbsolute      *int
	UnverifiedScene    bool
	AiredBeforeSeason  *int
	AiredBeforeEpisode *int
	AiredAfterSeason   *int
	Finale             *episodeinfo.Finale
}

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
		episode, err = createTVEpisode(ctx, tx, season, input)
		return err
	})
	if err != nil {
		return nil, err
	}
	return episode, nil
}

// createTVEpisode requires a season row read or created in tx and an input whose
// TVDBAiring, if any, is already resolved to ReleaseAt.
func createTVEpisode(ctx context.Context, tx *Tx, season *ent.Entity, input TVEpisodeInput) (*ent.EpisodeInfo, error) {
	row := tx.Catalog.Item.Create().SetKind(item.KindEpisode).SetContainer(season).
		SetTitle(input.Title).SetCleanTitle(cleanTVTitle(input.Title)).SetSortKey(float64(input.EpisodeNumber)).
		SetCatalogState(item.CatalogStateComplete).SetNillableRuntimeMin(input.RuntimeMin)
	switch {
	case input.ReleaseAt != nil:
		row.SetReleaseAt(input.ReleaseAt.UTC()).SetReleasePrecision(item.ReleasePrecisionInstant)
	case input.AirDate != nil:
		row.SetReleasePrecision(item.ReleasePrecisionDay)
	}
	node, err := row.Save(ctx)
	if err != nil {
		return nil, err
	}
	if err := createTVExternalID(ctx, tx.Catalog.ExternalID.Create().SetItemID(node.ID), item.KindEpisode.String(), input.TVDBID); err != nil {
		return nil, err
	}
	// The item edge sets the shared id. PostgreSQL rejects a second SetID.
	return tx.Catalog.EpisodeInfo.Create().SetItem(node).SetSeason(season).
		SetSeasonNumber(*season.Number).SetEpisodeNumber(input.EpisodeNumber).SetNillableAbsoluteNumber(input.AbsoluteNumber).
		SetNillableAirDate(input.AirDate).SetNillableSceneSeason(input.SceneSeason).
		SetNillableSceneEpisode(input.SceneEpisode).SetNillableSceneAbsolute(input.SceneAbsolute).
		SetUnverifiedScene(input.UnverifiedScene).SetNillableAiredBeforeSeason(input.AiredBeforeSeason).
		SetNillableAiredBeforeEpisode(input.AiredBeforeEpisode).SetNillableAiredAfterSeason(input.AiredAfterSeason).
		SetNillableFinale(input.Finale).Save(ctx)
}

func (store *Store) TVSeriesByTVDBID(ctx context.Context, tvdbID int64) (*ent.Entity, error) {
	return store.Catalog.ExternalID.Query().Where(tvdbIdentity(entity.KindSeries.String(), tvdbID)).
		QueryEntity().Where(entity.KindEQ(entity.KindSeries)).Only(ctx)
}

func (store *Store) TVEpisodeByTVDBID(ctx context.Context, tvdbID int64) (*ent.EpisodeInfo, error) {
	return store.Catalog.ExternalID.Query().Where(tvdbIdentity(item.KindEpisode.String(), tvdbID)).
		QueryItem().Where(item.KindEQ(item.KindEpisode)).QueryEpisodeInfo().WithItem().Only(ctx)
}

func (store *Store) TVSeason(ctx context.Context, seriesID int64, number int) (*ent.Entity, error) {
	return store.Catalog.Entity.Query().Where(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(seriesID), entity.NumberEQ(number),
		entity.HasParentWith(entity.KindEQ(entity.KindSeries))).Only(ctx)
}

func createTVExternalID(ctx context.Context, builder *ent.ExternalIDCreate, namespace string, tvdbID int64) error {
	if tvdbID <= 0 {
		return fmt.Errorf("TVDB %s ID must be positive", namespace)
	}
	return builder.SetProvider("tvdb").SetNamespace(namespace).SetValue(strconv.FormatInt(tvdbID, 10)).Exec(ctx)
}

func tvdbIdentity(namespace string, tvdbID int64) predicate.ExternalID {
	return externalid.And(externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ(namespace), externalid.ValueEQ(strconv.FormatInt(tvdbID, 10)))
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
			SetEntityID(input.SeriesID).SetSeriesType(newTVTitleSeriesType(input.SeriesType)).SetNillableUseSceneNumbering(input.UseSceneNumbering).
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
		alt, err = tx.Catalog.AltTitle.Create().SetEntity(series).SetTitle(input.Title).SetCleanTitle(cleanTVTitle(input.Title)).
			SetSource(input.Source).SetUsage(input.Usage).SetNillableLanguage(input.Language).SetSeasonScope(input.SeasonScope).Save(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return alt, nil
}

func cleanTVTitle(value string) string {
	return strings.Join(strings.Fields(norm.NFKC.String(cases.Fold().String(value))), " ")
}
