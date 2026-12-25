package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Node is a registered process (PLT-025, ARC-053, ARC-054). Times are
// database-clock epoch milliseconds (PLT-006); stopped_at_ms is zero while
// the node runs.
type Node struct{ ent.Schema }

func (Node) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("hostname").Default(""),
		field.String("version").Default(""),
		field.String("schema_version").Default(""),
		field.Strings("roles").Optional(),
		field.JSON("tools", map[string]string{}).Optional(),
		field.Int64("started_at_ms").Default(0),
		field.Int64("heartbeat_at_ms").Default(0),
		field.Int64("stopped_at_ms").Default(0),
	}
}

func (Node) Indexes() []ent.Index {
	return []ent.Index{index.Fields("heartbeat_at_ms")}
}
