package releaseparser

import (
	"encoding/json"

	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
)

// MovieFacts projects the runtime movie parser's typed observations onto the
// conformance axes. The evaluator only calls it for movie corpora. With the
// path entry hint the title is a file path, parsed by movie.ParsePath; with
// the folder entry hint it is a folder name, parsed by movie.ParseFolder.
func MovieFacts(title string, hints Hints) (Facts, error) {
	var parsed movie.Release
	var err error
	switch hints.Entry {
	case EntryPath:
		var found movie.PathRelease
		found, err = movie.ParsePath(title)
		parsed = found.Release
	case EntryFolder:
		parsed, err = movie.ParseFolder(title)
	default:
		parsed, err = movie.Parse(title)
	}
	if err != nil {
		return Facts{}, err
	}
	quality := parsed.Attributes
	return Facts{
		Structure: Axes{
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
		Attributes: Axes{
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
