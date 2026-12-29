package releaseparser

// TVFactsFromStructure reads video observations for an already parsed TV
// name. Path callers supply the selected fallback name and structure.
func TVFactsFromStructure(engine Engine, title string, structure TVRelease) (TVReleaseFacts, error) {
	if structure.Name != "" {
		title = structure.Name // Sonarr has turned a reversed name around.
	}
	sonarr, err := engine.ParseTVAttributes(title)
	if err != nil {
		return TVReleaseFacts{}, err
	}
	languages, err := engine.ParseTVLanguages(title)
	if err != nil {
		return TVReleaseFacts{}, err
	}

	// Shared codec, HDR and other video observations use the metadata
	// suffix when Sonarr found numbering. The series name cannot supply
	// those observations. Sonarr itself reads quality and revision from
	// the full name, and needs the full name to find an anime subgroup.
	metadata := title
	if structure.Tokens != "" {
		metadata = structure.Tokens
	}
	shared, err := engine.ParseMovie(metadata)
	if err != nil {
		return TVReleaseFacts{}, err
	}
	attrs := shared.Attributes
	attrs.Source = sonarr.Quality.Source
	attrs.Resolution = sonarr.Quality.Resolution
	attrs.Modifier = sonarr.Quality.Modifier
	attrs.Revision = sonarr.Revision
	attrs.Languages = languages
	attrs.Group = sonarr.Group
	if structure.SubGroup != "" {
		attrs.Group = structure.SubGroup
	}
	return TVReleaseFacts{Structure: structure, Attributes: attrs, NamedSource: sonarr.NamedSource}, nil
}
