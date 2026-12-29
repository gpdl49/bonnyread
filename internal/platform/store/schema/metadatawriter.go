package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// MetadataWriterSettings says whether one metadata writer runs after imports
// (06-import.md IMP-074, IMP-075). The id is the writer's id; a writer
// without a row is disabled.
type MetadataWriterSettings struct{ ent.Schema }

func (MetadataWriterSettings) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Bool("enabled").Default(false),
		field.Time("updated_at").Default(time.Now),
	}
}
