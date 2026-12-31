package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
)

type ProfileGeneration struct{ ent.Schema }

func (ProfileGeneration) Fields() []ent.Field {
	incremental := false
	return []ent.Field{
		field.Int("id").Immutable().Annotations(entsql.Annotation{Incremental: &incremental}),
		field.Int64("generation").NonNegative(),
	}
}
