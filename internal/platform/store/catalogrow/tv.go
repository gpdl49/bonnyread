package catalogrow

import (
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"fmt"
	"strconv"
	"time"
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

func CreateTVSeries(ctx context.Context, catalog *ent.Client, input TVSeriesInput) (*ent.Entity, error) {
	sortTitle := input.SortTitle
	if sortTitle == "" {
		sortTitle = input.Title
	}
	row := catalog.Entity.Create().SetKind(entity.KindSeries).SetTitle(input.Title).
		SetSortTitle(sortTitle).SetCleanTitle(CleanTitle(input.Title)).
		SetCatalogState(entity.CatalogStateComplete).SetNillableYear(input.Year)
	if input.Status != "" {
		row.SetStatus(input.Status)
	}
	series, err := row.Save(ctx)
	if err != nil {
		return nil, err
	}
	if err := createTVExternalID(ctx, catalog.ExternalID.Create().SetEntityID(series.ID), entity.KindSeries.String(), input.TVDBID); err != nil {
		return nil, err
	}
	// The entity edge sets the shared id. PostgreSQL rejects a second SetID.
	info := catalog.SeriesInfo.Create().SetEntity(series).SetOriginalLanguage(input.OriginalLanguage)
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

// CreateTVSeason requires a series row read or created in tx.
func CreateTVSeason(ctx context.Context, catalog *ent.Client, series *ent.Entity, input TVSeasonInput) (*ent.Entity, error) {
	season, err := catalog.Entity.Create().SetKind(entity.KindSeason).SetParent(series).
		SetNumber(input.Number).SetTitle(input.Title).SetSortTitle(input.Title).
		SetCleanTitle(CleanTitle(input.Title)).SetCatalogState(entity.CatalogStateComplete).Save(ctx)
	if err != nil {
		return nil, err
	}
	return season, createTVExternalID(ctx, catalog.ExternalID.Create().SetEntityID(season.ID), entity.KindSeason.String(), input.TVDBID)
}

type TVEpisodeInput struct {
	SeasonID           int64
	TVDBID             int64
	Title              string
	EpisodeNumber      int
	AbsoluteNumber     *int
	AirDate            *string
	ReleaseAt          *time.Time
	TVDBAiring         model.EpisodeAiring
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

// CreateTVEpisode requires a season row read or created in tx and an input whose
// TVDBAiring, if any, is already resolved to ReleaseAt.
func CreateTVEpisode(ctx context.Context, catalog *ent.Client, season *ent.Entity, input TVEpisodeInput) (*ent.EpisodeInfo, error) {
	row := catalog.Item.Create().SetKind(item.KindEpisode).SetContainer(season).
		SetTitle(input.Title).SetCleanTitle(CleanTitle(input.Title)).SetSortKey(float64(input.EpisodeNumber)).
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
	if err := createTVExternalID(ctx, catalog.ExternalID.Create().SetItemID(node.ID), item.KindEpisode.String(), input.TVDBID); err != nil {
		return nil, err
	}
	// The item edge sets the shared id. PostgreSQL rejects a second SetID.
	return catalog.EpisodeInfo.Create().SetItem(node).SetSeason(season).
		SetSeasonNumber(*season.Number).SetEpisodeNumber(input.EpisodeNumber).SetNillableAbsoluteNumber(input.AbsoluteNumber).
		SetNillableAirDate(input.AirDate).SetNillableSceneSeason(input.SceneSeason).
		SetNillableSceneEpisode(input.SceneEpisode).SetNillableSceneAbsolute(input.SceneAbsolute).
		SetUnverifiedScene(input.UnverifiedScene).SetNillableAiredBeforeSeason(input.AiredBeforeSeason).
		SetNillableAiredBeforeEpisode(input.AiredBeforeEpisode).SetNillableAiredAfterSeason(input.AiredAfterSeason).
		SetNillableFinale(input.Finale).Save(ctx)
}

func createTVExternalID(ctx context.Context, builder *ent.ExternalIDCreate, namespace string, tvdbID int64) error {
	if tvdbID <= 0 {
		return fmt.Errorf("TVDB %s ID must be positive", namespace)
	}
	return builder.SetProvider("tvdb").SetNamespace(namespace).SetValue(strconv.FormatInt(tvdbID, 10)).Exec(ctx)
}

func TVDBIdentity(namespace string, tvdbID int64) predicate.ExternalID {
	return externalid.And(externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ(namespace), externalid.ValueEQ(strconv.FormatInt(tvdbID, 10)))
}

// TVSeasonFolders returns the effective season folder setting for a TV TitleSlot.
func TVSeasonFolders(ctx context.Context, catalog *ent.Client, titleSlotID int64) (bool, error) {
	row, err := catalog.TitleSlot.Query().Where(titleslot.IDEQ(titleSlotID),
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
