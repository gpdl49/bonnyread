package evaluate

import (
	"slices"

	"github.com/gpdl49/bonnyread/internal/releaseparser"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
)

// EpisodeTarget identifies one episode in canonical season and episode order.
type EpisodeTarget struct {
	SeriesTitle string
	// Aliases are explicitly approved alternate names for the same series.
	Aliases []string
	Season  int
	Episode int
	// Daily matches releases by AirDate instead of Season and Episode.
	// AirDate is EpisodeInfo.air_date (yyyy-MM-dd, the original network's
	// local calendar date), never the UTC date of Item.release_at.
	Daily   bool
	AirDate string
}

func (r *run) matchEpisode(title string, target EpisodeTarget) releaseparser.LegacyTVRelease {
	matches := func(seriesTitle string) bool {
		if target.Daily {
			_, ok := tv.MatchDailyEpisode(title, seriesTitle, target.AirDate)
			return ok
		}
		return tv.MatchesSingleEpisode(title, seriesTitle, target.Season, target.Episode)
	}
	matched := matches(target.SeriesTitle) || slices.ContainsFunc(target.Aliases, matches)
	params := map[string]any{"seriesTitle": target.SeriesTitle, "season": target.Season, "episode": target.Episode}
	if target.Daily {
		params = map[string]any{"seriesTitle": target.SeriesTitle, "airDate": target.AirDate}
	}
	if !matched {
		r.add(StageMatch, r.matchCode(), Fail, params)
		return releaseparser.LegacyTVRelease{}
	}

	parsed, err := timedTVParse(title)
	if err != nil {
		r.unparseable("tv")
		return releaseparser.LegacyTVRelease{}
	}
	r.intake(parsed.Attributes)
	if !r.rejected {
		r.add(StageMatch, r.matchCode(), Pass, params)
	}
	return parsed
}
