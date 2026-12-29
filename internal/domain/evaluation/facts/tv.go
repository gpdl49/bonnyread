package facts

import (
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/releaseparser"
	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
)

// TV fills base with the TV facts used by the custom-format tester.
func TV(title string, base cond.Facts, item Item) (cond.Facts, error) {
	parsed, err := releaseparser.ParseTVRelease(title)
	if err != nil {
		base.Title = title
		return base, err
	}
	return FromTV(title, parsed, base, item), nil
}

// FromTV builds condition facts from an already parsed TV release.
func FromTV(title string, parsed releaseparser.LegacyTVRelease, base cond.Facts, item Item) cond.Facts {
	structure := parsed.Structure
	facts := FromMovie(title, movie.Release{Title: structure.Title, Year: structure.Year, Attributes: parsed.Attributes}, base, item)
	facts.Editions = cond.Known[[]string]{}
	facts.ReleaseType = cond.Known[string]{}
	if structure.Title == "" {
		facts.ParsedTitle = cond.Known[string]{}
	}

	switch {
	case structure.FullSeason:
		facts.ReleaseType = cond.Is("season_pack")
	case len(structure.Episodes) > 1:
		facts.ReleaseType = cond.Is("multi_episode")
	case structure.AirDate != "":
		facts.ReleaseType = cond.Is("single_episode")
	case len(structure.Episodes) == 1:
		facts.ReleaseType = cond.Is("single_episode")
		facts.Episode = cond.Is(structure.Episodes[0])
	}
	if len(structure.Seasons) == 1 && structure.AirDate == "" {
		facts.Season = cond.Is(structure.Seasons[0])
	}
	return facts
}
