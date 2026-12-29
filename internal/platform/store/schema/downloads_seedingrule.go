package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// SeedingRule is one rule of the seeding manager (05-downloads.md §14,
// DLD-097, DLD-098, DLD-101). The first enabled rule by priority whose scope
// matches a seeding Download decides when it is stopped or removed. scope
// holds internal/domain/downloads/seeding's Scope; the app validates it.
type SeedingRule struct{ ent.Schema }

func (SeedingRule) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(64).Immutable(),
		field.String("name").NotEmpty().MaxLen(200),
		field.Bool("enabled").Default(true),
		field.Int("priority").Default(0),
		field.JSON("scope", json.RawMessage{}).Optional(),
		field.Float("max_ratio").Min(0).Optional().Nillable(),
		field.Int64("min_seed_seconds").NonNegative().Default(0),
		field.Int64("max_seed_seconds").NonNegative().Optional().Nillable(),
		field.Int64("max_inactive_seconds").NonNegative().Optional().Nillable(),
		field.Enum("unlinked_mode").Values("provenance", "hardlink").Default("provenance"),
		field.Enum("when_unlinked").Values("keep", "remove_now", "remove_after_obligation").Default("keep"),
		field.Int64("min_seeders").NonNegative().Optional().Nillable(),
		field.Int64("unregistered_after_seconds").Positive().Default(3600),
		field.Enum("action").Values("stop", "remove", "remove_data").Default("remove"),
		field.Int("position").NonNegative().Default(0),
		field.Time("created_at").Default(domainNow).Immutable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}
