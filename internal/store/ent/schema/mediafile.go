package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

type MediaFile struct{ ent.Schema }

func (MediaFile) Fields() []ent.Field {
	return []ent.Field{
		field.Int("movie_id").Positive().Immutable(),
		field.String("path").NotEmpty().Immutable().Unique(),
		field.Int64("size_bytes").NonNegative(),
		field.Enum("source").Values("import", "reindex").Immutable(),
	}
}
