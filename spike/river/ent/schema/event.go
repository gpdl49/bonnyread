package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
)

type Event struct{ ent.Schema }

func (Event) Fields() []ent.Field {
	return []ent.Field{field.String("kind").NotEmpty()}
}

func (Event) Edges() []ent.Edge {
	return []ent.Edge{edge.To("item", Item.Type).Unique().Required()}
}
