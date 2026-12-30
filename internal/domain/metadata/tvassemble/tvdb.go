package tvassemble

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
)

// TVDBClient is the part of the native TVDB client that supplies TV structure.
type TVDBClient interface {
	SeriesExtended(ctx context.Context, id int64) (tvdb.Series, error)
	Episodes(ctx context.Context, id int64, order tvdb.EpisodeOrder) ([]tvdb.Episode, error)
}

var _ TVDBClient = (*tvdb.Client)(nil)

// TVDB is the default structure authority (MET-013).
type TVDB struct{ client TVDBClient }

var _ StructureAuthority = (*TVDB)(nil)

func NewTVDB(client TVDBClient) (*TVDB, error) {
	if client == nil {
		return nil, errors.New("TVDB structure requires a client")
	}
	return &TVDB{client: client}, nil
}

// Structure returns the complete structure or an error, never a partial series,
// so a failed fetch cannot look like removed episodes or absolute numbers.
func (t *TVDB) Structure(ctx context.Context, series metadata.Ref) (Snapshot, error) {
	id, err := strconv.ParseInt(series.ID, 10, 64)
	if series.Source != tvdb.SourceID || series.Kind != metadata.Series || err != nil || id <= 0 {
		return Snapshot{}, errors.New("TVDB structure requires a TVDB series reference")
	}
	record, err := t.client.SeriesExtended(ctx, id)
	if err != nil {
		return Snapshot{}, fmt.Errorf("fetch TVDB series: %w", err)
	}
	episodes, err := t.episodes(ctx, id, tvdb.DefaultOrder)
	if err != nil {
		return Snapshot{}, err
	}
	var absolute []tvdb.Episode
	if slices.ContainsFunc(record.Seasons, func(season tvdb.Season) bool { return season.Type.Type == "absolute" }) {
		if absolute, err = t.episodes(ctx, id, tvdb.AbsoluteOrder); err != nil {
			return Snapshot{}, err
		}
	}
	return normalizeTVDB(record, episodes, absolute)
}

func (t *TVDB) episodes(ctx context.Context, id int64, order tvdb.EpisodeOrder) ([]tvdb.Episode, error) {
	episodes, err := t.client.Episodes(ctx, id, order)
	if errors.Is(err, metadata.ErrNotFound) {
		// The series exists. ErrNotFound would tell callers that it does not.
		return nil, fmt.Errorf("TVDB has no %s episode order for the series", order)
	}
	if err != nil {
		return nil, fmt.Errorf("fetch TVDB %s episode order: %w", order, err)
	}
	return episodes, nil
}

func normalizeTVDB(record tvdb.Series, episodes, absolute []tvdb.Episode) (Snapshot, error) {
	firstAired, err := localDate(&record.FirstAired)
	if err != nil {
		return Snapshot{}, fmt.Errorf("TVDB series %d: %w", record.ID, err)
	}
	snapshot := Snapshot{Series: Series{
		Ref:              tvdbRef(metadata.Series, record.ID),
		Name:             record.Name,
		FirstAired:       firstAired,
		OriginalCountry:  record.OriginalCountry,
		OriginalLanguage: record.OriginalLanguage,
		Status:           strings.TrimSpace(record.Status.Name),
		Airing:           &metadatarepo.TVDBAiring{OriginalCountry: record.OriginalCountry, AirsTime: record.AirsTime},
	}}
	if year, err := strconv.Atoi(record.Year); err == nil && year > 0 {
		snapshot.Series.Year = &year
	}
	addTVDBTexts(&snapshot.Series, record)

	for _, season := range record.Seasons {
		if season.Type.ID != record.DefaultSeasonType {
			continue
		}
		if season.ID <= 0 || season.Number < 0 {
			return Snapshot{}, fmt.Errorf("TVDB series %d has an invalid season", record.ID)
		}
		snapshot.Seasons = append(snapshot.Seasons, Season{
			Ref: tvdbRef(metadata.Season, season.ID), Number: season.Number, Name: season.Name,
		})
	}
	slices.SortFunc(snapshot.Seasons, func(a, b Season) int { return cmp.Compare(a.Number, b.Number) })
	seasons := make(map[int]*Season, len(snapshot.Seasons))
	for i := range snapshot.Seasons {
		season := &snapshot.Seasons[i]
		if seasons[season.Number] != nil {
			return Snapshot{}, fmt.Errorf("TVDB series %d repeats season %d", record.ID, season.Number)
		}
		seasons[season.Number] = season
	}

	positions := make(map[int64]tvdb.Episode, len(absolute))
	for _, episode := range absolute {
		positions[episode.ID] = episode
	}
	seen := make(map[int64]bool, len(episodes))
	for _, episode := range episodes {
		if episode.ID <= 0 || episode.Number < 0 || (episode.SeriesID != 0 && episode.SeriesID != record.ID) {
			return Snapshot{}, fmt.Errorf("TVDB series %d has an invalid episode", record.ID)
		}
		// A repeat means that the pages shifted while they were being read.
		if seen[episode.ID] {
			return Snapshot{}, fmt.Errorf("TVDB series %d repeats episode %d", record.ID, episode.ID)
		}
		seen[episode.ID] = true
		season := seasons[episode.SeasonNumber]
		if season == nil {
			return Snapshot{}, fmt.Errorf("TVDB episode %d is in unlisted season %d", episode.ID, episode.SeasonNumber)
		}
		airDate, err := localDate(episode.Aired)
		if err != nil {
			return Snapshot{}, fmt.Errorf("TVDB episode %d: %w", episode.ID, err)
		}
		normalized := Episode{
			Ref: tvdbRef(metadata.Episode, episode.ID), Name: episode.Name,
			SeasonNumber: episode.SeasonNumber, EpisodeNumber: episode.Number,
			AirDate: airDate, RuntimeMin: episode.RuntimeMin, TranslationLanguages: episode.NameTranslations,
		}
		// Number is the position in the absolute order. A special that is still
		// in season 0 there has no absolute number.
		if position, ok := positions[episode.ID]; ok && position.Number > 0 && (episode.SeasonNumber != 0 || position.SeasonNumber != 0) {
			normalized.AbsoluteNumber = &position.Number
		}
		if episode.SeasonNumber == 0 && (episode.AirsBeforeSeason != nil || episode.AirsBeforeEpisode != nil || episode.AirsAfterSeason != nil) {
			normalized.Placement = &Placement{
				BeforeSeason: episode.AirsBeforeSeason, BeforeEpisode: episode.AirsBeforeEpisode, AfterSeason: episode.AirsAfterSeason,
			}
		}
		season.Episodes = append(season.Episodes, normalized)
	}
	for _, season := range snapshot.Seasons {
		slices.SortFunc(season.Episodes, func(a, b Episode) int { return cmp.Compare(a.EpisodeNumber, b.EpisodeNumber) })
		for i := 1; i < len(season.Episodes); i++ {
			if number := season.Episodes[i].EpisodeNumber; number == season.Episodes[i-1].EpisodeNumber {
				return Snapshot{}, fmt.Errorf("TVDB series %d repeats season %d episode %d", record.ID, season.Number, number)
			}
		}
	}
	return snapshot, nil
}

func addTVDBTexts(series *Series, record tvdb.Series) {
	add := func(texts *[]Text, language, value string) {
		if text := (Text{Language: language, Value: value}); value != "" && !slices.Contains(*texts, text) {
			*texts = append(*texts, text)
		}
	}
	for _, alias := range record.Aliases {
		add(&series.Aliases, alias.Language, alias.Name)
	}
	for _, translation := range record.Translations.NameTranslations {
		if translation.IsAlias {
			add(&series.Aliases, translation.Language, translation.Name)
		} else {
			add(&series.Names, translation.Language, translation.Name)
		}
		for _, alias := range translation.Aliases {
			add(&series.Aliases, translation.Language, alias)
		}
	}
	for _, alias := range record.Translations.Aliases {
		if !slices.ContainsFunc(series.Aliases, func(text Text) bool { return text.Value == alias }) {
			add(&series.Aliases, "", alias)
		}
	}
	for _, translation := range record.Translations.OverviewTranslations {
		add(&series.Overviews, translation.Language, translation.Overview)
	}
}

// localDate keeps the published date unchanged. An empty date is unknown.
func localDate(value *string) (*string, error) {
	if value == nil || *value == "" {
		return nil, nil
	}
	if _, err := time.Parse(time.DateOnly, *value); err != nil {
		return nil, errors.New("invalid local air date")
	}
	return value, nil
}

func tvdbRef(kind metadata.EntityKind, id int64) metadata.Ref {
	return metadata.Ref{Source: tvdb.SourceID, Kind: kind, ID: strconv.FormatInt(id, 10)}
}
