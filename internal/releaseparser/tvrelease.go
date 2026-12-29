package releaseparser

import (
	"errors"

	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
)

// LegacyTVRelease is the parsed TV structure and the video attributes shared by
// profile testing, release evaluation and library-file evaluation.
type LegacyTVRelease struct {
	Structure   tv.Release
	Attributes  movie.Attributes
	NamedSource bool
}

// ParseTVRelease reads Sonarr's attributes from the complete name. It can
// still read quality and other attributes from a name without TV numbering.
func ParseTVRelease(title string) (LegacyTVRelease, error) {
	structure, err := tv.Parse(title)
	if err != nil && !errors.Is(err, tv.ErrNotParsed) {
		return LegacyTVRelease{}, err
	}
	return tvRelease(title, structure)
}

func tvRelease(title string, structure tv.Release) (LegacyTVRelease, error) {
	if structure.Name != "" {
		title = structure.Name // Sonarr has turned a reversed name around.
	}
	sonarr, err := tv.ParseAttributes(title)
	if err != nil {
		return LegacyTVRelease{}, err
	}
	languages, err := tv.ParseLanguages(title)
	if err != nil {
		return LegacyTVRelease{}, err
	}

	// Shared codec, HDR and other video observations use the metadata
	// suffix when Sonarr found numbering. The series name cannot supply
	// those observations. Sonarr itself reads quality and revision from
	// the full name, and needs the full name to find an anime subgroup.
	metadata := title
	if structure.Tokens != "" {
		metadata = structure.Tokens
	}
	shared, err := movie.Parse(metadata)
	if err != nil {
		return LegacyTVRelease{}, err
	}
	attrs := shared.Attributes
	attrs.Source = sonarr.Quality.Source
	attrs.Resolution = sonarr.Quality.Resolution
	attrs.Modifier = sonarr.Quality.Modifier
	attrs.Revision = movie.Revision(sonarr.Revision)
	attrs.Languages = languages
	attrs.Group = sonarr.Group
	if structure.SubGroup != "" {
		attrs.Group = structure.SubGroup
	}
	return LegacyTVRelease{Structure: structure, Attributes: attrs, NamedSource: sonarr.NamedSource}, nil
}
