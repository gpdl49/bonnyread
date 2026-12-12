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
	}
}

func (ExtraFile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("media_file_id", "path").Unique()}
}
