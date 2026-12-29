package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// The effective media-management presets of the linked PCD databases
// (07-profiles §4). Only the PCD materialiser writes them. A movie preset
// comes from a radarr table and a TV preset from a sonarr table.

// presetFields are the fields every preset table has.
func presetFields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Enum("kind").Values("movie", "tv").Immutable(),
		// Qualified as <database short name>/<name> (PRF-053).
		field.String("name").NotEmpty(),
		field.Enum("origin").Values("upstream", "detached").Default("upstream"),
		field.Int64("pcd_entity_id"),
		field.Int64("version").Positive().Default(1),
	)
}

func presetIndexes() []ent.Index {
	return []ent.Index{
		index.Fields("kind", "name").Unique(),
		index.Fields("pcd_entity_id").Unique(),
	}
}

// NamingPreset is one naming preset. Fields of the other media kind are
// empty.
type NamingPreset struct{ ent.Schema }

func (NamingPreset) Fields() []ent.Field {
	return append(presetFields(),
		field.Bool("rename").Default(true),
		field.Bool("replace_illegal_characters").Default(false),
		// A canonical colon mode; empty when upstream's value is unknown.
		field.String("colon_replacement_format").Default(""),
		field.String("custom_colon_replacement_format").Default(""),
		field.String("movie_format").Default(""),
		field.String("movie_folder_format").Default(""),
		field.String("standard_episode_format").Default(""),
		field.String("daily_episode_format").Default(""),
		field.String("anime_episode_format").Default(""),
		field.String("series_folder_format").Default(""),
		field.String("season_folder_format").Default(""),
		field.String("multi_episode_style").Default(""),
	)
}

func (NamingPreset) Indexes() []ent.Index { return presetIndexes() }

// MediaSettingsPreset is one media-settings preset.
type MediaSettingsPreset struct{ ent.Schema }

func (MediaSettingsPreset) Fields() []ent.Field {
	return append(presetFields(),
		// The EVL-068 policy; empty when upstream's value is unknown.
		field.String("propers_repacks").Default(""),
		field.Bool("enable_media_info").Default(true),
	)
}

func (MediaSettingsPreset) Indexes() []ent.Index { return presetIndexes() }

// QualitySizePreset is one quality-size definition set.
type QualitySizePreset struct{ ent.Schema }

func (QualitySizePreset) Fields() []ent.Field {
	return append(presetFields(),
		field.JSON("rows", []model.QualitySize{}),
	)
}

func (QualitySizePreset) Indexes() []ent.Index { return presetIndexes() }
