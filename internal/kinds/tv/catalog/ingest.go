package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

// ErrTVCatalogDiffers means that the series is already in the catalog with
// different metadata. Ingestion only adds a series; it does not refresh one.
var ErrTVCatalogDiffers = errors.New("tv_catalog_differs")

// unknownTVEpisodeTitle marks an episode whose title is not known yet (IMP-034).
const unknownTVEpisodeTitle = "TBA"

// IngestTVSeries adds a series with all its seasons and episodes in one
// transaction, and reports whether it created them. If the catalog already holds
// the same series, only a missing IMDb link may be added. A different version returns
// ErrTVCatalogDiffers without writing anything.
func IngestTVSeries(ctx context.Context, db *store.Store, input model.TVCatalogSeries) (series *ent.Entity, created bool, err error) {
	seasons, err := resolveSeries(input)
	if err != nil {
		return nil, false, err
	}
	err = db.Transact(ctx, func(tx *store.Tx) error {
		known, err := tx.Catalog.ExternalID.Query().Where(catalogrow.TVDBIdentity(entity.KindSeries.String(), input.TVDBID)).WithEntity().Only(ctx)
		if err == nil {
			series = known.Edges.Entity
			if known.State == externalid.StateActive && series != nil && series.CatalogState == entity.CatalogStateStub {
				created = true
				return completeTVStub(ctx, tx, series, input, seasons)
			}
			if err := compareTVSeries(ctx, tx, known, input, seasons); err != nil {
				return err
			}
			return addIMDbSeriesLink(ctx, tx, series.ID, input.IMDbID)
		}
		if !ent.IsNotFound(err) {
			return err
		}
		created = true
		suggestion := SuggestTVSeriesType(input.Seasons)
		series, err = catalogrow.CreateTVSeries(ctx, tx.Catalog, catalogrow.TVSeriesInput{
			TVDBID: input.TVDBID, Title: input.Title, Year: input.Year, OriginalLanguage: input.OriginalLanguage,
			SuggestedSeriesType: suggestion.Type, SuggestedSeriesTypeOrigin: suggestion.Origin,
		})
		if err != nil {
			return fmt.Errorf("TVDB series %d: %w", input.TVDBID, err)
		}
		if _, err := addTVStructure(ctx, tx, series, seasons); err != nil {
			return err
		}
		return addIMDbSeriesLink(ctx, tx, series.ID, input.IMDbID)
	})
	if err != nil {
		return nil, false, err
	}
	return series, created, nil
}

func addTVStructure(ctx context.Context, tx *store.Tx, series *ent.Entity, seasons []resolvedTVSeason) (TVRefreshDelta, error) {
	var added TVRefreshDelta
	for _, season := range seasons {
		row, err := catalogrow.CreateTVSeason(ctx, tx.Catalog, series, season.TVSeasonInput)
		if err != nil {
			return added, fmt.Errorf("TVDB season %d: %w", season.TVDBID, err)
		}
		addTVRow(&added.Seasons.Added, row.ID)
		for _, episode := range season.episodes {
			info, err := catalogrow.CreateTVEpisode(ctx, tx.Catalog, row, episode)
			if err != nil {
				return added, fmt.Errorf("TVDB episode %d: %w", episode.TVDBID, err)
			}
			addTVRow(&added.Episodes.Added, info.ID)
		}
	}
	return added, nil
}

func completeTVStub(ctx context.Context, tx *store.Tx, series *ent.Entity, input model.TVCatalogSeries, seasons []resolvedTVSeason) error {
	refresh := &tvRefresh{tx: tx, series: series}
	now := time.Now()
	row, err := refresh.applySeries(ctx, input, now)
	if err != nil {
		return err
	}
	added, err := addTVStructure(ctx, tx, row, seasons)
	if err != nil {
		return err
	}
	if err := applyNewFollowMembers(ctx, tx, row.ID, added.Seasons.Added, added.Episodes.Added, false, now); err != nil {
		return err
	}
	*series = *row
	return addIMDbSeriesLink(ctx, tx, row.ID, input.IMDbID)
}

// A replay may fill a missing link. Either unique-key conflict means the
// catalog already has a mapping, which optional enrichment must preserve.
func addIMDbSeriesLink(ctx context.Context, tx *store.Tx, seriesID int64, value string) error {
	if value == "" {
		return nil
	}
	query := store.Bind(tx.IsPostgres(), `INSERT INTO external_ids
        (provider, namespace, value, entity_id, created_at, updated_at)
        VALUES ('imdb', 'series', ?, ?, ?, ?) ON CONFLICT DO NOTHING`)
	now := time.Now().UTC()
	_, err := tx.SQL.ExecContext(ctx, query, value, seriesID, now, now)
	return err
}

type resolvedTVSeason struct {
	catalogrow.TVSeasonInput
	episodes []catalogrow.TVEpisodeInput
}

// resolve supplies missing titles and derives release instants.
func resolveSeries(input model.TVCatalogSeries) ([]resolvedTVSeason, error) {
	seasons := make([]resolvedTVSeason, 0, len(input.Seasons))
	for _, season := range input.Seasons {
		resolved := resolvedTVSeason{TVSeasonInput: catalogrow.TVSeasonInput{TVDBID: season.TVDBID, Number: season.Number, Title: season.Title}}
		if strings.TrimSpace(season.Title) == "" {
			resolved.Title = "Season " + strconv.Itoa(season.Number)
			if season.Number == 0 {
				resolved.Title = "Specials"
			}
		}
		for _, episode := range season.Episodes {
			releaseAt, err := resolveEpisodeAiring(input.Airing, episode.AirDate)
			if err != nil {
				return nil, fmt.Errorf("TVDB episode %d: %w", episode.TVDBID, err)
			}
			title := episode.Title
			if strings.TrimSpace(title) == "" {
				title = unknownTVEpisodeTitle
			}
			runtimeMin := episode.RuntimeMin
			if runtimeMin != nil && *runtimeMin <= 0 {
				runtimeMin = nil
			}
			resolved.episodes = append(resolved.episodes, catalogrow.TVEpisodeInput{
				TVDBID: episode.TVDBID, Title: title, EpisodeNumber: episode.Number, AbsoluteNumber: episode.AbsoluteNumber,
				AirDate: episode.AirDate, ReleaseAt: releaseAt, RuntimeMin: runtimeMin, AiredBeforeSeason: episode.AiredBeforeSeason,
				AiredBeforeEpisode: episode.AiredBeforeEpisode, AiredAfterSeason: episode.AiredAfterSeason,
			})
		}
		seasons = append(seasons, resolved)
	}
	return seasons, nil
}

// compareTVSeries checks only what ingestion writes from its input, so scene
// numbering and other later additions do not count as differences.
func compareTVSeries(ctx context.Context, tx *store.Tx, known *ent.ExternalID, input model.TVCatalogSeries, seasons []resolvedTVSeason) error {
	differs := func(kind string, tvdbID int64) error {
		return fmt.Errorf("%w: TVDB %s %d", ErrTVCatalogDiffers, kind, tvdbID)
	}
	series := known.Edges.Entity
	if known.State != externalid.StateActive || series == nil || series.Kind != entity.KindSeries {
		return differs("series", input.TVDBID)
	}
	info, err := series.QuerySeriesInfo().Only(ctx)
	if err != nil {
		return err
	}
	if series.CatalogState != entity.CatalogStateComplete || series.Title != input.Title ||
		!equalPtr(series.Year, input.Year) || info.OriginalLanguage != input.OriginalLanguage {
		return differs("series", input.TVDBID)
	}

	inSeries := entity.And(entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series.ID))
	seasonIDs, err := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ(entity.KindSeason.String()),
		externalid.StateEQ(externalid.StateActive), externalid.HasEntityWith(inSeries)).WithEntity().All(ctx)
	if err != nil {
		return err
	}
	storedSeasons := make(map[string]*ent.Entity, len(seasonIDs))
	for _, id := range seasonIDs {
		storedSeasons[id.Value] = id.Edges.Entity
	}
	episodeIDs, err := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("tvdb"), externalid.NamespaceEQ(item.KindEpisode.String()),
		externalid.StateEQ(externalid.StateActive), externalid.HasItemWith(item.HasContainerWith(inSeries))).
		WithItem(func(query *ent.ItemQuery) { query.WithEpisodeInfo() }).All(ctx)
	if err != nil {
		return err
	}
	storedEpisodes := make(map[string]*ent.Item, len(episodeIDs))
	for _, id := range episodeIDs {
		storedEpisodes[id.Value] = id.Edges.Item
	}

	// Matched rows leave the maps, so a repeated input ID cannot match twice.
	episodeCount := 0
	for _, season := range seasons {
		key := strconv.FormatInt(season.TVDBID, 10)
		row := storedSeasons[key]
		delete(storedSeasons, key)
		if row == nil || row.CatalogState != entity.CatalogStateComplete || row.Title != season.Title || !equalPtr(row.Number, &season.Number) {
			return differs("season", season.TVDBID)
		}
		episodeCount += len(season.episodes)
		for _, episode := range season.episodes {
			key := strconv.FormatInt(episode.TVDBID, 10)
			node := storedEpisodes[key]
			delete(storedEpisodes, key)
			if node == nil || !sameTVEpisode(node, row, episode) {
				return differs("episode", episode.TVDBID)
			}
		}
	}
	// Count the nodes too: one without an active TVDB ID is not in the maps.
	storedSeasonCount, err := tx.Catalog.Entity.Query().Where(inSeries).Count(ctx)
	if err != nil {
		return err
	}
	storedEpisodeCount, err := tx.Catalog.Item.Query().Where(item.HasContainerWith(inSeries)).Count(ctx)
	if err != nil {
		return err
	}
	if storedSeasonCount != len(seasons) || storedEpisodeCount != episodeCount {
		return differs("series", input.TVDBID)
	}
	return nil
}

func sameTVEpisode(node *ent.Item, season *ent.Entity, input catalogrow.TVEpisodeInput) bool {
	info := node.Edges.EpisodeInfo
	return info != nil && node.CatalogState == item.CatalogStateComplete && node.Title == input.Title &&
		info.SeasonID == season.ID && info.EpisodeNumber == input.EpisodeNumber &&
		equalPtr(info.AbsoluteNumber, input.AbsoluteNumber) && equalPtr(info.AirDate, input.AirDate) &&
		sameInstant(node.ReleaseAt, input.ReleaseAt) && (input.RuntimeMin == nil || equalPtr(node.RuntimeMin, input.RuntimeMin)) &&
		equalPtr(info.AiredBeforeSeason, input.AiredBeforeSeason) &&
		equalPtr(info.AiredBeforeEpisode, input.AiredBeforeEpisode) &&
		equalPtr(info.AiredAfterSeason, input.AiredAfterSeason)
}

func equalPtr[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func sameInstant(a, b *time.Time) bool {
	return a == b || a != nil && b != nil && a.Equal(*b)
}

func resolveEpisodeAiring(airing model.EpisodeAiring, date *string) (*time.Time, error) {
	if airing != nil {
		return airing.ReleaseAt(date)
	}
	if date == nil {
		return nil, nil
	}
	return nil, errors.New("no TVDB air time zone for the original country")
}
