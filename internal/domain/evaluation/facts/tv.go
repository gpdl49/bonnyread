package facts

import (
	"regexp"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

var multiTag = regexp.MustCompile(`(?i)(^|[^\pL\pN])multi([^\pL\pN]|$)`)

// TV fills base with the TV facts used by the custom-format tester.
func TV(engine releaseparser.Engine, title string, base cond.Facts, item Item) (cond.Facts, error) {
	parsed, err := engine.ParseTVRelease(title)
	if err != nil {
		base.Title = title
		return base, err
	}
	return FromTV(title, parsed, base, item), nil
}

// FromTV builds condition facts from an already parsed TV release.
func FromTV(title string, parsed releaseparser.TVReleaseFacts, base cond.Facts, item Item) cond.Facts {
	structure := parsed.Structure
	if !parsed.Attributes.Multi && len(item.MultiLanguages) > 0 {
		parsed.Attributes.Multi = multiTag.MatchString(title)
	}
	facts := FromMovie(title, releaseparser.MovieRelease{Title: structure.Title, Year: structure.Year, Attributes: parsed.Attributes}, base, item)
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
