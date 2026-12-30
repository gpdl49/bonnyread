package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// MediaSettings holds the per-kind media settings that evaluation reads
// (07-profiles MediaSettingsPreset). A kind without a row uses the
// defaults. propers_repacks is the propers policy of EVL-068.
type MediaSettings struct{ ent.Schema }

func (MediaSettings) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Enum("media_kind").Values("movie", "tv").Immutable(),
		field.Enum("propers_repacks").Values("prefer_and_upgrade", "do_not_upgrade", "do_not_prefer").Default("prefer_and_upgrade"),
		field.Int("movie_availability_delay_days").Default(0),
		field.Int64("version").Positive().Default(1),
	)
}

func (MediaSettings) Indexes() []ent.Index {
	return []ent.Index{index.Fields("media_kind").Unique()}
}
