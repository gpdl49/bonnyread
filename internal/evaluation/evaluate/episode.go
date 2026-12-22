package evaluate

import (
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
	"golang.org/x/text/unicode/norm"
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

var episodeCoordinate = regexp.MustCompile(`[Ss][0-9]+[Ee][0-9]+`)

func (r *run) matchEpisode(title string, target EpisodeTarget) movie.Release {
	offset := -1
	matches := func(seriesTitle string) bool {
		if target.Daily {
			at, ok := tv.MatchDailyEpisode(title, seriesTitle, target.AirDate)
			if ok {
				offset = at
			}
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
		return movie.Release{}
	}

	// The TV matcher already verified the coordinate is unique. Start the
	// attribute parse there so words in the series name cannot affect quality.
	if !target.Daily {
		offset = episodeCoordinate.FindStringIndex(title)[0]
	}
	parsed, err := movie.Parse(title[offset:])
	if err != nil {
		r.unparseable("tv")
		return movie.Release{}
	}
	r.intake(parsed.Attributes)
	if !r.rejected {
		r.add(StageMatch, r.matchCode(), Pass, params)
	}
	seriesTitle := strings.Join(strings.FieldsFunc(title[:offset], func(c rune) bool {
		return c == '.' || c == '_' || c == '-' || unicode.IsSpace(c)
	}), " ")
	return movie.Release{Title: norm.NFC.String(seriesTitle), Attributes: parsed.Attributes}
}
