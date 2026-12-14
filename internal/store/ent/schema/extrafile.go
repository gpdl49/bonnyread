package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type ExtraFile struct{ ent.Schema }

func (ExtraFile) Fields() []ent.Field {
	return []ent.Field{
		field.Int("media_file_id").Positive().Immutable(),
		field.String("path").NotEmpty().Immutable(),
		field.Enum("kind").Values("subtitle", "nfo", "image").Immutable(),
		field.Bool("managed").Immutable(),
		// Subtitle tags parsed from the file name; empty or false otherwise.
		field.String("language").Default("").Immutable(),
		field.Bool("forced").Default(false).Immutable(),
		field.Bool("hearing_impaired").Default(false).Immutable(),
	}
}

func (ExtraFile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("media_file_id", "path").Unique()}
}
