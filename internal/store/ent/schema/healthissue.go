package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type HealthIssue struct{ ent.Schema }

func (HealthIssue) Fields() []ent.Field {
	return []ent.Field{
		field.String("check_id").NotEmpty().Immutable(),
		field.String("subject_key").NotEmpty().Immutable(),
		field.String("node_id").Optional().Nillable().Immutable(),
		field.Enum("severity").Values("info", "warning", "error"),
		field.String("code").NotEmpty(),
		field.JSON("args", json.RawMessage{}).Optional(),
		field.String("docs_url").Default(""),
		field.Time("first_seen"),
		field.Time("last_seen"),
		field.Time("resolved_at").Optional().Nillable(),
	}
}

func (HealthIssue) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("check_id", "subject_key", "node_id").
			Unique().
			Annotations(entsql.IndexWhere("resolved_at IS NULL")),
		index.Fields("resolved_at"),
	}
}