package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// Subject stores the current write fence for an Item workflow.
type Subject struct{ ent.Schema }

func (Subject) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Int64("generation").Positive(),
		field.Int64("job_id").Positive(),
		field.Int("attempt").Positive(),
	}
}
