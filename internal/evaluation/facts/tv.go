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
// Sonarr supplies structure, quality and release group. The shared video
// rules fill the remaining attributes from the episode coordinate onward
// when present. A title without TV numbering still gets its attributes.
func TV(title string, base cond.Facts, item Item) (cond.Facts, error) {
	structure, err := tv.Parse(title)
	numbered := err == nil
	if err != nil && !errors.Is(err, tv.ErrNotParsed) {
		facts := base
		facts.Title = title
		return facts, err
	}
	attributes, err := tv.ParseAttributes(title)
	if err != nil {
		base.Title = title
		return base, err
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
	parsed.Attributes.Source = attributes.Quality.Source
	parsed.Attributes.Resolution = attributes.Quality.Resolution
	parsed.Attributes.Modifier = attributes.Quality.Modifier
	parsed.Attributes.Group = attributes.Group
	if structure.SubGroup != "" {
		parsed.Attributes.Group = structure.SubGroup
	}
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
