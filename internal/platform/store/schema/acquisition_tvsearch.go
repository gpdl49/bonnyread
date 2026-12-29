package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// TV acquisition is keyed by ItemSlot, never by season and episode numbers.
// TV episode downloads are Downloads with one DownloadTarget each (D20).

// TVSearch is one release search for an ItemSlot. IndexerSearch rows hold its
// results under the same search ID.
type TVSearch struct{ ent.Schema }

func (TVSearch) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Int64("item_slot_id").Immutable(),
		field.Enum("state").Values("queued", "succeeded", "failed").Default("queued"),
		field.Time("created_at").Default(domainNow).Immutable(),
	}
}

func (TVSearch) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item_slot", ItemSlot.Type).Field("item_slot_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (TVSearch) Indexes() []ent.Index {
	return []ent.Index{index.Fields("item_slot_id")}
}
