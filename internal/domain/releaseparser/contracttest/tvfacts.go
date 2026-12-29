package contracttest

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

// TVFacts projects the runtime TV parser's typed observations onto the
// conformance axes. A title without TV numbering yields no structure
// observations. Attributes come from the shared runtime attribute parser.
// With the path entry hint the title is a file path, parsed by tv.ParsePath,
// and attributes are read from the name the release was parsed from.
func (p Projection) TVFacts(title string, hints releaseparser.Hints) (releaseparser.Facts, error) {
	var parsed releaseparser.TVRelease
	var err error
	if hints.Entry == releaseparser.EntryPath {
		var found releaseparser.TVPathRelease
		found, err = p.Engine.ParseTVPath(title)
		parsed, title = found.TVRelease, found.Name
	} else {
		parsed, err = p.Engine.ParseTV(title)
	}
	if parsed.Name != "" {
		title = parsed.Name // a reversed name, turned around
	}
	facts := releaseparser.Facts{Structure: releaseparser.Axes{}, Attributes: releaseparser.Axes{}}
	rejected := errors.Is(err, releaseparser.ErrNotParsed)
	if rejected {
		// No TV numbering is a rejection, as Sonarr's ParseTitle returns null,
		// and an observation of absence on every other axis.
		parsed, err = releaseparser.TVRelease{}, nil
	}
	if err != nil {
		return releaseparser.Facts{}, err
	}
	{
		facts.Structure = releaseparser.Axes{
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

	release, err := releaseparser.TVFactsFromStructure(p.Engine, title, parsed)
	if err != nil {
		return releaseparser.Facts{}, err
	}
	attributes := release.Attributes

	facts.Attributes = releaseparser.Axes{
		"source":         nullable(attributes.Source),
		"resolution":     nullable(attributes.Resolution),
		"language":       observe(attributes.Languages),
		"codec":          nullable(attributes.Codec),
		"hdr":            observe(attributes.HDR),
		"hardcoded_subs": observe(attributes.HardcodedSubs),
		"obfuscated":     observe(attributes.Obfuscated),
		"group":          nullable(attributes.Group),
		"hash":           nullable(parsed.Hash),
		"revision":       observe(attributes.Revision),
	}
	if attributes.Modifier != "" {
		facts.Attributes["modifier"] = observe(attributes.Modifier)
	}
	return facts, nil
}

func nonNil(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}
