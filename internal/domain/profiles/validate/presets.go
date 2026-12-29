package validate

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/pcdcodec"
)

// Presets re-express the CHECK and NOT NULL constraints of the PCD
// media-management tables. The media kind is part of the entity name.

// presetKind returns the media kind of the name, recording a problem when
// the name has none.
func (v *validator) presetKind() string {
	value, ok := v.scalar("name")
	var name string
	if ok && decode(value, &name) == nil {
		if kind, _, ok := pcdcodec.SplitPresetName(name); ok {
			return kind
		}
	}
	v.add(CodeValueType, "name", "a preset name is movie/<name> or tv/<name>")
	return ""
}

func (v *validator) text(field string, required bool) string {
	value, ok := v.scalar(field)
	var s string
	if ok && !isNull(value) && decode(value, &s) != nil {
		v.add(CodeValueType, field, "%s must be a string", field)
		return ""
	}
	if required && strings.TrimSpace(s) == "" {
		v.add(CodeRequired, field, "%s is required", field)
	}
	return s
}

func (v *validator) boolean(field string) {
	value, ok := v.scalar(field)
	var b *bool
	if !ok || decode(value, &b) != nil || b == nil {
		v.add(CodeRequired, field, "%s must be true or false", field)
	}
}

func (v *validator) enum(field string, known func(string) bool) {
	if s := v.text(field, true); s != "" && !known(s) {
		v.add(CodeValueType, field, "unknown %s", field)
	}
}

var movieNamingFields = []string{"movie_format", "movie_folder_format"}

var tvNamingFields = []string{"standard_episode_format", "daily_episode_format", "anime_episode_format",
	"series_folder_format", "season_folder_format"}

func (v *validator) naming() {
	kind := v.presetKind()
	if kind == "" {
		return
	}
	v.boolean("rename")
	v.boolean("replace_illegal_characters")
	var own, foreign []string
	colon := func(mode string) bool { _, ok := pcdcodec.RadarrColonValue(mode); return ok }
	if kind == pcdcodec.KindTV {
		own, foreign = tvNamingFields, movieNamingFields
		colon = func(mode string) bool { _, ok := pcdcodec.SonarrColonValue(mode); return ok }
		v.text("custom_colon_replacement_format", false)
		v.enum("multi_episode_style", func(s string) bool { _, ok := pcdcodec.MultiStyleValue(s); return ok })
	} else {
		own, foreign = movieNamingFields, append(slices.Clone(tvNamingFields), "custom_colon_replacement_format", "multi_episode_style")
	}
	for _, field := range own {
		v.text(field, true)
	}
	for _, field := range foreign {
		if value, ok := v.scalar(field); ok && !isNull(value) {
			v.add(CodeValueType, field, "a %s naming preset has no %s", kind, field)
		}
	}
	v.enum("colon_replacement_format", colon)
}

func (v *validator) mediaSettings() {
	v.presetKind()
	v.boolean("enable_media_info")
	v.enum("propers_repacks", func(s string) bool { _, ok := pcdcodec.PropersValue(s); return ok })
}

func (v *validator) qualitySize() {
	v.presetKind()
	rows := v.members("rows")
	if len(rows) == 0 {
		v.add(CodeRequired, "rows", "the preset has no quality")
	}
	for _, path := range rows {
		parsed, _ := merge.ParsePath(v.a, path)
		if !pcdcodec.KnownQuality(parsed.Key) {
			v.add(CodeValueType, path, "unknown quality")
		}
		var row struct {
			Min       *json.Number `json:"min"`
			Max       *json.Number `json:"max"`
			Preferred *json.Number `json:"preferred"`
		}
		if decode(v.fields["rows"][path], &row) != nil {
			v.add(CodeValueType, path, "the row must be an object of min, max and preferred")
			continue
		}
		for _, n := range []*json.Number{row.Min, row.Max, row.Preferred} {
			if n == nil {
				v.add(CodeRequired, path, "min, max and preferred are required")
				break
			}
			if f, err := n.Float64(); err != nil || f < 0 {
				v.add(CodeValueType, path, "sizes must not be negative")
				break
			}
		}
	}
}
