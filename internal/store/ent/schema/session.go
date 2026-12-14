package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type Session struct{ ent.Schema }

func (Session) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // SHA-256 of a random cookie.
		field.Time("expires_at").Immutable(),
		// Sessions created before users existed have no user and are refused.
		field.String("user_id").Optional(),
		// The user's principal_version at creation or at the session's own
		// security change; an older value is refused (IAM-016).
		field.Int64("principal_version").Default(0),
		field.Time("created_at").Optional().Nillable().Default(time.Now).Immutable(),
	}
}

func (Session) Indexes() []ent.Index {
	return []ent.Index{index.Fields("user_id")}
}
