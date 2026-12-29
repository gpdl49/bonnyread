package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// HealthIssue stores one health check result (PLT-092). An active issue has
// no resolved_at. node_id is empty for cluster-scoped checks so the partial
// unique index also covers them (SQLite treats NULLs as distinct).
type HealthIssue struct{ ent.Schema }

func (HealthIssue) Fields() []ent.Field {
	return []ent.Field{
		field.String("check_id").NotEmpty().Immutable(),
		field.String("code").NotEmpty().Immutable(),
		field.String("subject").NotEmpty().Immutable(),
		field.String("node_id").Default("").Immutable(),
		field.Enum("severity").Values("info", "warning", "error"),
		field.JSON("args", json.RawMessage{}).Optional(),
		field.String("docs_url").Default(""),
		field.Time("first_seen").Immutable(),
		field.Time("last_seen"),
		field.Time("resolved_at").Optional().Nillable(),
	}
}

func (HealthIssue) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("check_id", "code", "subject", "node_id").
			Unique().
			Annotations(entsql.IndexWhere("resolved_at IS NULL")),
		index.Fields("resolved_at"),
	}
}
