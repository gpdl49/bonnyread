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
}

var episodeCoordinate = regexp.MustCompile(`[Ss][0-9]+[Ee][0-9]+`)

func (r *run) matchEpisode(title string, target EpisodeTarget) movie.Release {
	matches := func(seriesTitle string) bool {
		return tv.MatchesSingleEpisode(title, seriesTitle, target.Season, target.Episode)
	}
	matched := matches(target.SeriesTitle) || slices.ContainsFunc(target.Aliases, matches)
	params := map[string]any{"seriesTitle": target.SeriesTitle, "season": target.Season, "episode": target.Episode}
	if !matched {
		r.add(StageMatch, r.matchCode(), Fail, params)
		return movie.Release{}
	}

	// The TV matcher already verified the coordinate is unique. Start the
	// attribute parse there so words in the series name cannot affect quality.
	offset := episodeCoordinate.FindStringIndex(title)[0]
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
