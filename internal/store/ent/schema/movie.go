package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Movie represents the one monitored fixture movie and its one slot.
type Movie struct{ ent.Schema }

func (Movie) Fields() []ent.Field {
	return []ent.Field{
		field.Enum("kind").Values("movie").Default("movie").Immutable(),
		field.String("metadata_id").NotEmpty().MaxLen(128).Immutable().Unique(),
		field.String("title").NotEmpty().Immutable(),
		field.Int("year").Positive().Immutable(),
		field.String("slot").NotEmpty().Immutable(),
	}
}

func (Movie) Indexes() []ent.Index {
	return []ent.Index{index.Fields("kind").Unique()}
}
