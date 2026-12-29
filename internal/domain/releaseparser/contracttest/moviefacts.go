package contracttest

import (
	"encoding/json"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

// Projection maps an engine to the evaluator's corpus axes.
type Projection struct {
	Engine releaseparser.Engine
}

// MovieFacts projects the runtime movie parser's typed observations onto the
// conformance axes. The evaluator only calls it for movie corpora. With the
// path entry hint the title is a file path, parsed by movie.ParsePath; with
// the folder entry hint it is a folder name, parsed by movie.ParseFolder.
func (p Projection) MovieFacts(title string, hints releaseparser.Hints) (releaseparser.Facts, error) {
	var parsed releaseparser.MovieRelease
	var err error
	switch hints.Entry {
	case releaseparser.EntryPath:
		var found releaseparser.MoviePathRelease
		found, err = p.Engine.ParseMoviePath(title)
		parsed = found.MovieRelease
	case releaseparser.EntryFolder:
		parsed, err = p.Engine.ParseMovieFolder(title)
	default:
		parsed, err = p.Engine.ParseMovie(title)
	}
	if err != nil {
		return releaseparser.Facts{}, err
	}
	quality := parsed.Attributes
	return releaseparser.Facts{
		Structure: releaseparser.Axes{
			"title":            nullable(parsed.Title),
			"alternate_titles": observedList(parsed.AlternateTitles),
			"year":             nullable(parsed.Year),
			"secondary_year":   nullable(parsed.SecondaryYear),
			"editions":         observedList(parsed.Editions),
			"imdb_id":          nullable(parsed.IMDbID),
			"tmdb_id":          nullable(parsed.TMDbID),
			// Radarr would return no result; the yearless observations above
			// are Bonnyread's own and stay available.
			"rejected": observe(parsed.Rejected),
		},
		Attributes: releaseparser.Axes{
			"source":         nullable(quality.Source),
			"resolution":     nullable(quality.Resolution),
			"modifier":       observe(quality.Modifier),
			"codec":          nullable(quality.Codec),
			"hdr":            observe(quality.HDR),
			"language":       observe(quality.Languages),
			"group":          nullable(quality.Group),
			"hash":           nullable(quality.Hash),
			"hardcoded_subs": observe(quality.HardcodedSubs),
			"revision":       observe(quality.Revision),
			"obfuscated":     observe(quality.Obfuscated),
		},
	}, nil
}

func observe(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err) // All projected observations have fixed JSON types.
	}
	return encoded
}

func nullable[T string | int](value T) json.RawMessage {
	var zero T
	if value == zero {
		return observe(nil)
	}
	return observe(value)
}

func observedList(values []string) json.RawMessage {
	if values == nil {
		values = []string{}
	}
	return observe(values)
}
