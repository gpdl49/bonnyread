package tv

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

// Daily series are searched, matched and imported by EpisodeInfo.air_date: the
// local calendar date of first broadcast as the structure authority publishes
// it (DOM-014, IMP-098). Item.release_at is a UTC instant, and its date can be
// a day later than the date in scene names, so it is never used here.
var ErrDailyAmbiguous = releaseparser.ErrSharedTVAirDate

var errDailyMismatch = errors.New("the release does not name this daily episode")

// dailyAirDate returns the episode's valid local air date.
func dailyAirDate(info *ent.EpisodeInfo) (string, bool) {
	if info == nil || info.AirDate == nil {
		return "", false
	}
	if _, err := time.Parse(time.DateOnly, *info.AirDate); err != nil {
		return "", false
	}
	return *info.AirDate, true
}

func slotDaily(slot *ent.ItemSlot) bool {
	return valueOf(slot.Edges.TitleSlot.Edges.Title.SeriesType) == title.SeriesTypeDaily
}

// episodeCriteria describes the slot's episode for search and evaluation.
func episodeCriteria(slot *ent.ItemSlot, seriesTitle string, tvdbID int64) acquisition.TVEpisode {
	info := slot.Edges.Item.Edges.EpisodeInfo
	criteria := acquisition.TVEpisode{Title: seriesTitle, TVDBID: tvdbID, Season: info.SeasonNumber, Episode: info.EpisodeNumber}
	if slotDaily(slot) {
		criteria.Daily = true
		criteria.AirDate, _ = dailyAirDate(info)
	}
	return criteria
}

// dailyDates contains every catalogued episode on a date, even when some
// episodes are unmonitored, in a different season, or already have a file.
type dailyDates map[string][]*ent.EpisodeInfo

func loadDailyDates(ctx context.Context, catalog *ent.Client, seriesID int64, dates ...string) (dailyDates, error) {
	rows, err := catalog.EpisodeInfo.Query().Where(episodeinfo.AirDateIn(dates...), episodeinfo.ProviderDeletedEQ(false),
		episodeinfo.HasSeasonWith(entity.ParentIDEQ(seriesID))).
		Order(episodeinfo.BySeasonNumber(), episodeinfo.ByEpisodeNumber(), episodeinfo.ByID()).All(ctx)
	if err != nil {
		return nil, err
	}
	byDate := make(dailyDates, len(dates))
	for _, row := range rows {
		byDate[valueOf(row.AirDate)] = append(byDate[valueOf(row.AirDate)], row)
	}
	return byDate, nil
}

func (dates dailyDates) resolve(parsed releaseparser.TVRelease) (*ent.EpisodeInfo, error) {
	episodes := dates[parsed.AirDate]
	if len(episodes) == 1 && (parsed.AirDatePart == 0 || parsed.AirDatePart == 1) {
		return episodes[0], nil
	}
	numbers := make([]releaseparser.TVEpisodeNumber, len(episodes))
	for i, info := range episodes {
		numbers[i] = releaseparser.TVEpisodeNumber{Season: info.SeasonNumber, Episode: info.EpisodeNumber}
	}
	part, err := releaseparser.ResolveTVAirDatePart(numbers, parsed.AirDatePart)
	if err != nil {
		return nil, err
	}
	return episodes[part], nil
}

// resolveDailyEpisode checks the date and part against the requested TVDB episode.
func resolveDailyEpisode(engine releaseparser.Engine, name string, episode acquisition.TVEpisode, dates dailyDates) (releaseparser.TVRelease, error) {
	parsed, err := engine.ParseTV(name)
	if errors.Is(err, releaseparser.ErrAmbiguousTVDate) {
		return releaseparser.TVRelease{}, err
	}
	if parsed.AirDate == "" {
		return releaseparser.TVRelease{}, nil
	}
	if parsed.AirDate != episode.AirDate {
		return releaseparser.TVRelease{}, errDailyMismatch
	}
	info, err := dates.resolve(parsed)
	if err != nil {
		return releaseparser.TVRelease{}, err
	}
	if info.SeasonNumber != episode.Season || info.EpisodeNumber != episode.Episode {
		return releaseparser.TVRelease{}, errDailyMismatch
	}
	return parsed, nil
}

func matchesDailySeries(engine releaseparser.Engine, name, series, date string, aliases []string, year int) bool {
	matches := func(seriesTitle string) bool {
		_, ok := engine.MatchTVDailyEpisode(name, seriesTitle, date, year)
		return ok
	}
	return matches(series) || slices.ContainsFunc(aliases, matches)
}

func checkDailyPayload(ctx context.Context, engine releaseparser.Engine, catalog *ent.Client, series *ent.Entity, info *ent.EpisodeInfo, filename, release string) error {
	airDate, ok := dailyAirDate(info)
	if !ok {
		return fmt.Errorf("%w: the episode has no local air date", ErrImportMismatch)
	}
	aliases, _, err := SceneTitles(ctx, catalog, series.ID, info.SeasonNumber)
	if err != nil {
		return err
	}
	dates, err := loadDailyDates(ctx, catalog, series.ID, airDate)
	if err != nil {
		return err
	}
	episode := acquisition.TVEpisode{Title: series.Title, Season: info.SeasonNumber, Episode: info.EpisodeNumber, AirDate: airDate}
	year := valueOf(series.Year)
	for _, input := range []struct{ kind, name string }{{"release title", release}, {"filename", filename}} {
		parsed, err := resolveDailyEpisode(engine, input.name, episode, dates)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrImportMismatch, input.kind, err)
		}
		var matched bool
		if parsed.AirDate != "" {
			matched = matchesDailySeries(engine, input.name, series.Title, airDate, aliases, year)
		} else {
			matches := func(name string) bool {
				return engine.MatchTVSingleEpisode(input.name, name, episode.Season, episode.Episode, year)
			}
			matched = matches(series.Title) || slices.ContainsFunc(aliases, matches)
		}
		if !matched {
			return fmt.Errorf("%w: the %s does not identify the episode", ErrImportMismatch, input.kind)
		}
	}
	return nil
}
