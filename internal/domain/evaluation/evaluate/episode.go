package evaluate

import (
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

// EpisodeTarget identifies one episode in canonical season and episode order.
type EpisodeTarget struct {
	Title       string
	SeriesTitle string
	SeriesYear  int
	// Aliases are explicitly approved alternate names for the same series.
	Aliases []string
	Season  int
	Episode int
	// AllowSpecial enables season zero for a monitored special.
	AllowSpecial bool
	// Daily matches releases by AirDate instead of Season and Episode.
	// AirDate is EpisodeInfo.air_date (yyyy-MM-dd, the original network's
	// local calendar date), never the UTC date of Item.release_at.
	Daily   bool
	AirDate string
	// AirDatePart is set only after the catalogue has resolved that part.
	AirDatePart int
}

func (r *run) matchEpisode(title string, target EpisodeTarget) releaseparser.TVReleaseFacts {
	matches := func(seriesTitle string) bool {
		if target.Daily {
			_, ok := r.c.engine.MatchTVDailyEpisode(title, seriesTitle, target.AirDate, target.SeriesYear)
			return ok
		}
		return (target.Season != 0 || target.AllowSpecial) &&
			r.c.engine.MatchTVSingleEpisode(title, seriesTitle, target.Season, target.Episode, target.SeriesYear)
	}
	matched := matches(target.SeriesTitle) || slices.ContainsFunc(target.Aliases, matches)
	params := map[string]any{"seriesTitle": target.SeriesTitle, "season": target.Season, "episode": target.Episode}
	if target.Daily {
		params = map[string]any{"seriesTitle": target.SeriesTitle, "airDate": target.AirDate}
	}
	if !matched {
		r.add(StageMatch, r.matchCode(), Fail, params)
		return releaseparser.TVReleaseFacts{}
	}

	parsed, err := timedTVParse(r.c.engine, title)
	if err != nil {
		r.unparseable("tv")
		return releaseparser.TVReleaseFacts{}
	}
	if target.Daily && parsed.Structure.AirDatePart != target.AirDatePart {
		r.add(StageMatch, r.matchCode(), Fail, params)
		return releaseparser.TVReleaseFacts{}
	}
	r.intake(parsed.Attributes)
	if !r.rejected {
		r.add(StageMatch, r.matchCode(), Pass, params)
	}
	return parsed
}
