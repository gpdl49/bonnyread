package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type MediaFile struct{ ent.Schema }

func (MediaFile) Fields() []ent.Field {
	return []ent.Field{
		field.Int("movie_id").Positive().Immutable(),
		field.String("path").NotEmpty().Immutable(),
		field.String("root_id").Default("").Immutable(),
		field.String("candidate_id").Optional().Immutable(),
		field.String("file_key").Optional().Unique().Immutable(),
		field.Enum("transfer").Values("in_place").Optional().Immutable(),
		field.Int64("size_bytes").NonNegative(),
		field.Enum("source").Values("import", "reindex", "library_import").Immutable(),
	}
}

func (MediaFile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("root_id", "path").Unique()}
}
