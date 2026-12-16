package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

type TorrentClient struct{ ent.Schema }

func (TorrentClient) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("url").NotEmpty(),
		field.Enum("mode").Values("cookie", "bearer", "qui"),
		field.String("username").Sensitive().Default(""),
		field.String("secret").Sensitive().Default(""),
	}
}
