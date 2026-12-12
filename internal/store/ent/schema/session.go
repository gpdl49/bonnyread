package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

type Session struct{ ent.Schema }

func (Session) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // SHA-256 of a random cookie.
		field.Time("expires_at").Immutable(),
	}
}
