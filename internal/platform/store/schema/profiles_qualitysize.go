package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// QualitySize stores local overrides of the built-in video allowances.
type QualitySize struct{ ent.Schema }

func (QualitySize) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Float("min_mb_per_minute").Min(0),
		field.Float("preferred_mb_per_minute").Min(0),
		field.Float("max_mb_per_minute").Positive().Optional().Nillable(),
	}
}
