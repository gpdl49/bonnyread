package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// ItemSlot holds one item's user monitoring and coverage in a version slot.
type ItemSlot struct{ ent.Schema }

func (ItemSlot) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("item_id").Immutable(),
		field.Int64("title_slot_id").Immutable(),
		field.String("slot_definition_id").NotEmpty().Immutable(),
		field.Bool("monitored").Default(false),
		field.Bool("search_hold").Default(false),
		field.Enum("coverage").Values("none", "partial", "complete").Default("none"),
		field.Int("version").Positive().Default(1),
		// The edition or release this slot wants (DOM-048). Columns added to
		// existing tables carry no foreign key, so the migration stays
		// expand-only; the writer keeps the reference valid.
		field.Int64("target_edition_id").Optional().Nillable(),
		// Stops import from switching target_edition_id.
		field.Bool("edition_locked").Default(false),
	)
}

func (ItemSlot) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item", Item.Type).Field("item_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("title_slot", TitleSlot.Type).Field("title_slot_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (ItemSlot) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("item_id", "slot_definition_id").Unique(),
		index.Fields("title_slot_id"),
	}
}

func (ItemSlot) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{"item_slot_version_positive": "version >= 1"})}
}
