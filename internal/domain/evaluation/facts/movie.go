// Package facts builds condition Facts (EVL-028) from the runtime parser's
// output and the release metadata acquisition supplies.
package facts

import (
	"slices"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

// Item is what Facts need from the matched movie.
type Item struct {
	// OriginalLanguage resolves the "original" sentinel and replaces an
	// unknown parsed language (EVL-029). Empty means not known.
	OriginalLanguage string
	// MultiLanguages expand a MULTI tag: the indexer's multi_languages
	// setting (EVL-029).
	MultiLanguages []string
}

// sources maps parser source names onto the PCD names of §3.5.
var sources = map[string]string{
	"hdtv":  "television",
	"webdl": "web_dl",
}

// Movie fills base with the facts the runtime movie parser observes in
// title. base carries acquisition's release metadata (size, indexer flags,
// indexer, protocol, declared languages and so on) with its own known
// flags; those fields are kept. When the title does not parse, base is
// returned with only the title known and the parser error.
func Movie(engine releaseparser.Engine, title string, base cond.Facts, item Item) (cond.Facts, error) {
	parsed, err := engine.ParseMovie(title)
	if err != nil {
		facts := base
		facts.Title = title
		if item.OriginalLanguage != "" {
			facts.OriginalLanguage = cond.Is(item.OriginalLanguage)
		}
		return facts, err
	}
	return FromMovie(title, parsed, base, item), nil
}

// FromMovie is Movie for a title the caller already parsed, so evaluation
// parses each release once (EVL-001). The canonical quality id is derived
// from the parsed axes (EVL-032). Audio and container stay Unknown: the
// parser does not report audio axes or the extension.
func FromMovie(title string, parsed releaseparser.MovieRelease, base cond.Facts, item Item) cond.Facts {
	facts := base
	facts.Title = title
	if item.OriginalLanguage != "" {
		facts.OriginalLanguage = cond.Is(item.OriginalLanguage)
	}
	attrs := parsed.Attributes

	facts.ParsedTitle = cond.Is(parsed.Title)
	facts.ReleaseGroup = cond.Is(attrs.Group)
	facts.Editions = cond.Is(slices.Clone(parsed.Editions))
	source := attrs.Source
	if mapped, ok := sources[source]; ok {
		source = mapped
	}
	facts.Source = cond.Is(source)
	resolution := ""
	if attrs.Resolution > 0 {
		resolution = strconv.Itoa(attrs.Resolution) + "p"
	}
	facts.Resolution = cond.Is(resolution)
	facts.QualityModifier = cond.Is(attrs.Modifier)
	facts.Quality = cond.Is(quality.Derive(attrs.Source, attrs.Resolution, attrs.Modifier))
	facts.Codec = cond.Is(attrs.Codec)
	facts.HDR = cond.Is(slices.Clone(attrs.HDR))
	facts.ReleaseType = cond.Is("")
	if parsed.Year > 0 {
		facts.Year = cond.Is(parsed.Year)
	}
	if !facts.Languages.Known || len(facts.Languages.Value) == 0 {
		facts.Languages = cond.Is(languages(attrs, item))
	}
	return facts
}

// languages aggregates parsed languages per EVL-029 for a title without
// indexer-declared languages.
func languages(attrs releaseparser.MovieAttributes, item Item) []string {
	out := slices.Clone(attrs.Languages)
	if attrs.Multi {
		for _, language := range item.MultiLanguages {
			if !slices.Contains(out, language) {
				out = append(out, language)
			}
		}
		if len(out) > 1 {
			out = slices.DeleteFunc(out, func(language string) bool { return language == "Unknown" })
		}
	}
	if item.OriginalLanguage != "" && len(out) == 1 && out[0] == "Unknown" {
		out = []string{item.OriginalLanguage}
	}
	if out == nil {
		out = []string{}
	}
	return out
}
