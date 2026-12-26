package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Exclusion is "never add automatically" and/or "never let users request"
// (DOM-097), keyed by an external reference or by one catalog node. Entity
// exclusions are evaluated as predicates at admission, never per item.
type Exclusion struct{ ent.Schema }

func (Exclusion) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		// Validated against the provider registry (DOM-006).
		field.String("provider").Optional().Nillable().Immutable(),
		field.String("namespace").Optional().Nillable().Immutable(),
		field.String("value").Optional().Nillable().Immutable(),
		field.Int64("entity_id").Optional().Nillable().Immutable(),
		field.Int64("item_id").Optional().Nillable().Immutable(),
		field.Enum("applies_to").Values("auto_adds", "user_requests", "both"),
		field.Enum("reason").Values("manual", "removed_with_exclusion", "keyword_rule"),
		field.String("note").Optional().Nillable().MaxLen(1024),
		field.String("created_by").Optional().Nillable().Immutable(),
	)
}

func (Exclusion) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Immutable().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("item", Item.Type).Field("item_id").Unique().Immutable().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("creator", User.Type).Field("created_by").Unique().Immutable().Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (Exclusion) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("provider", "namespace", "value").Unique().Annotations(entsql.IndexWhere("value IS NOT NULL")),
		index.Fields("entity_id").Unique().Annotations(entsql.IndexWhere("entity_id IS NOT NULL")),
		index.Fields("item_id").Unique().Annotations(entsql.IndexWhere("item_id IS NOT NULL")),
	}
}

func (Exclusion) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"exclusion_key": "((provider IS NOT NULL AND namespace IS NOT NULL AND value IS NOT NULL AND entity_id IS NULL AND item_id IS NULL) OR " +
			"(provider IS NULL AND namespace IS NULL AND value IS NULL AND ((entity_id IS NOT NULL) <> (item_id IS NOT NULL))))",
	})}
}
