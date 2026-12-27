package facts

import (
	"errors"
	"regexp"

	"github.com/gpdl49/bonnyread/internal/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
)

var episodeCoordinate = regexp.MustCompile(`[Ss][0-9]+[Ee][0-9]+`)

// TV fills base with the facts the runtime TV parser observes in a title
// that names no particular episode, as custom-format tests do (PRF-090).
// The structure comes from the Sonarr cascade (D8); the attributes come from
// the shared attribute parser, read from the episode coordinate on when the
// title has one, as episode evaluation does, so words in the series name
// cannot change quality. A title without TV numbering still gets its
// attributes and keeps release_type, season and episode Unknown.
func TV(title string, base cond.Facts, item Item) (cond.Facts, error) {
	structure, err := tv.Parse(title)
	numbered := err == nil
	if err != nil && !errors.Is(err, tv.ErrNotParsed) {
		facts := base
		facts.Title = title
		return facts, err
	}
	from := title
	if at := episodeCoordinate.FindStringIndex(title); at != nil {
		from = title[at[0]:]
	}
	parsed, err := movie.Parse(from)
	if err != nil {
		facts := base
		facts.Title = title
		return facts, err
	}
	parsed.Title, parsed.Year, parsed.Editions = structure.Title, structure.Year, nil
	facts := FromMovie(title, parsed, base, item)
	facts.Editions = cond.Known[[]string]{}
	facts.ReleaseType = cond.Known[string]{}
	if !numbered {
		facts.ParsedTitle = cond.Known[string]{}
		return facts, nil
	}
	switch {
	case structure.FullSeason:
		facts.ReleaseType = cond.Is("season_pack")
	case len(structure.Episodes) > 1:
		facts.ReleaseType = cond.Is("multi_episode")
	case len(structure.Episodes) == 1:
		facts.ReleaseType = cond.Is("single_episode")
		facts.Episode = cond.Is(structure.Episodes[0])
	}
	if len(structure.Seasons) == 1 {
		facts.Season = cond.Is(structure.Seasons[0])
	}
	return facts, nil
}
