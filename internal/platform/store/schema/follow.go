package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Follow holds the policy for future members of a catalog entity in one
// version slot. The first supported policies are the TV series/season
// containment policies in DOM-074. One-shot request presets live on the intent.
type Follow struct{ ent.Schema }

func (Follow) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("entity_id").Immutable(),
		field.String("slot_definition_id").Immutable(),
		field.Enum("admission").Values("all"),
		field.Enum("monitor").Values("all", "none"),
		field.Bool("search_on_add"),
	)
}

func (Follow) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Required().Immutable().Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (Follow) Indexes() []ent.Index {
	return []ent.Index{index.Fields("entity_id", "slot_definition_id").Unique()}
}

func (Follow) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"follow_admission": "admission = 'all'",
		"follow_monitor":   "monitor IN ('all', 'none')",
	})}
}
