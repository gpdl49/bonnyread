package pcdcodec

import (
	"slices"
	"strings"
)

// The media-management presets (PRF-078). PCD keeps them in one table per
// arr, and radarr and sonarr rows may share a name, so a preset's entity
// name is its media kind and its PCD name, "movie/Default" or "tv/Default".

// Media kinds of a preset.
const (
	KindMovie = "movie"
	KindTV    = "tv"
)

// PresetArr is the arr whose tables hold presets of a media kind.
func PresetArr(kind string) (string, bool) {
	switch kind {
	case KindMovie:
		return "radarr", true
	case KindTV:
		return "sonarr", true
	}
	return "", false
}

// PresetName is the entity name of the preset called name.
func PresetName(kind, name string) string { return kind + "/" + name }

// SplitPresetName splits an entity name into its media kind and PCD name.
func SplitPresetName(entity string) (kind, name string, ok bool) {
	kind, name, ok = strings.Cut(entity, "/")
	if _, known := PresetArr(kind); !ok || !known || name == "" {
		return "", "", false
	}
	return kind, name, true
}

// Canonical values in PCD order: the Sonarr integer is the index.
var (
	colonModes  = []string{"delete", "dash", "space_dash", "space_dash_space", "smart", "custom"}
	radarrColon = []string{"delete", "dash", "spaceDash", "spaceDashSpace", "smart"}
	multiStyles = []string{"extend", "duplicate", "repeat", "scene", "range", "prefixed_range"}
	propers     = map[string]string{
		"doNotPrefer": "DoNotPrefer", "preferAndUpgrade": "PreferAndUpgrade", "doNotUpgradeAutomatically": "DoNotUpgrade",
	}
)

func at(values []string, i int64) (string, bool) {
	if i < 0 || i >= int64(len(values)) {
		return "", false
	}
	return values[i], true
}

// RadarrColon decodes radarr_naming.colon_replacement_format.
func RadarrColon(value string) (string, bool) {
	return at(colonModes, int64(slices.Index(radarrColon, value)))
}

// RadarrColonValue encodes a colon mode; Radarr has no custom mode.
func RadarrColonValue(mode string) (string, bool) {
	return at(radarrColon, int64(slices.Index(colonModes, mode)))
}

// SonarrColon decodes sonarr_naming.colon_replacement_format.
func SonarrColon(value int64) (string, bool) { return at(colonModes, value) }

// SonarrColonValue encodes a colon mode as the Sonarr integer.
func SonarrColonValue(mode string) (int64, bool) {
	i := slices.Index(colonModes, mode)
	return int64(i), i >= 0
}

// MultiStyle decodes sonarr_naming.multi_episode_style.
func MultiStyle(value int64) (string, bool) { return at(multiStyles, value) }

// MultiStyleValue encodes a multi-episode style as the Sonarr integer.
func MultiStyleValue(style string) (int64, bool) {
	i := slices.Index(multiStyles, style)
	return int64(i), i >= 0
}

// Propers decodes a propers_repacks value into the EVL-068 policy.
func Propers(value string) (string, bool) {
	p, ok := propers[value]
	return p, ok
}

// PropersValue encodes a propers policy.
func PropersValue(policy string) (string, bool) {
	for value, p := range propers {
		if p == policy {
			return value, true
		}
	}
	return "", false
}
