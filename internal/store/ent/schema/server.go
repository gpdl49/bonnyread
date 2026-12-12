package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

type Server struct{ ent.Schema }

func (Server) Fields() []ent.Field {
	return []ent.Field{
		field.String("instance_id").NotEmpty().Immutable().Unique(),
		field.String("owner_name").NotEmpty().Immutable(),
		field.Bytes("owner_hash").NotEmpty().Sensitive().Immutable(),
		field.Bytes("owner_salt").NotEmpty().Sensitive().Immutable(),
	}
}
