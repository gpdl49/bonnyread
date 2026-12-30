package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// ImportOp is the durable execution state of one library mutation.
type ImportOp struct{ ent.Schema }

func (ImportOp) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("owner").NotEmpty().Immutable(),
		field.JSON("plan", []byte{}).Immutable(),
		field.Enum("state").Values("planned", "staged", "transformed", "retired", "committed", "recorded", "cleaned", "done", "failed"),
		field.JSON("evidence", []byte{}).Optional(),
	}
}

func (ImportOp) Indexes() []ent.Index {
	return []ent.Index{index.Fields("owner"), index.Fields("state")}
}
