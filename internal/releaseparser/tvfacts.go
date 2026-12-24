package releaseparser

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
)

// TVFacts projects the runtime TV parser's typed observations onto the
// conformance axes. A title without TV numbering yields no structure
// observations. Attributes come from the shared runtime attribute parser.
// With the path entry hint the title is a file path, parsed by tv.ParsePath,
// and attributes are read from the name the release was parsed from.
func TVFacts(title string, hints Hints) (Facts, error) {
	var parsed tv.Release
	var err error
	if hints.Entry == EntryPath {
		var found tv.PathRelease
		found, err = tv.ParsePath(title)
		parsed, title = found.Release, found.Name
	} else {
		parsed, err = tv.Parse(title)
	}
	if parsed.Name != "" {
		title = parsed.Name // a reversed name, turned around
	}
	facts := Facts{Structure: Axes{}, Attributes: Axes{}}
	rejected := errors.Is(err, tv.ErrNotParsed)
	if rejected {
		// No TV numbering is a rejection, as Sonarr's ParseTitle returns null,
		// and an observation of absence on every other axis.
		parsed, err = tv.Release{}, nil
	}
	if err != nil {
		return Facts{}, err
	}
	{
		facts.Structure = Axes{
			"title":            nullable(parsed.Title),
			"year":             nullable(parsed.Year),
			"seasons":          observe(nonNil(parsed.Seasons)),
			"episodes":         observe(nonNil(parsed.Episodes)),
			"absolute_numbers": observe(nonNil(parsed.AbsoluteNumbers)),
			"air_date":         nullable(parsed.AirDate),
			"air_date_part":    nullable(parsed.AirDatePart),
			"full_season":      observe(parsed.FullSeason),
			"multi_season":     observe(parsed.MultiSeason()),
			"partial_season":   observe(parsed.PartialSeason),
			"possible_special": observe(parsed.PossibleSpecial()),
			"special":          observe(parsed.Special),
			"rejected":         observe(rejected),
		}
	}

	attributes, err := tv.ParseAttributes(title)
	if err != nil {
		return Facts{}, err
	}
	languages, err := tv.ParseLanguages(title)
	if err != nil {
		return Facts{}, err
	}
	// Codec, HDR, hardcoded subtitles and obfuscation have no Sonarr
	// parser; they come from the shared runtime attribute rules.
	shared, err := movie.Parse(title)
	if err != nil {
		return Facts{}, err
	}
	quality := attributes.Quality
	group := attributes.Group
	if parsed.SubGroup != "" {
		group = parsed.SubGroup
	}
	facts.Attributes = Axes{
		"source":         nullable(quality.Source),
		"resolution":     nullable(quality.Resolution),
		"language":       observe(languages),
		"codec":          nullable(shared.Attributes.Codec),
		"hdr":            observe(shared.Attributes.HDR),
		"hardcoded_subs": observe(shared.Attributes.HardcodedSubs),
		"obfuscated":     observe(shared.Attributes.Obfuscated),
		"group":          nullable(group),
		"hash":           nullable(parsed.Hash),
		"revision":       observe(attributes.Revision),
	}
	if quality.Modifier != "" {
		facts.Attributes["modifier"] = observe(quality.Modifier)
	}
	return facts, nil
}

func nonNil(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}
