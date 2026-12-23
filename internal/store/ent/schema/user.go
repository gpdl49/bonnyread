package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// User is a person or automation principal (IAM-010). The first-live slice
// holds one built-in role per user with an all-kinds scope; role assignments
// with scopes (IAM-063) replace the role column later.
type User struct{ ent.Schema }

func (User) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // UUIDv7.
		field.Enum("kind").Values("human", "service").Immutable(),
		field.String("username").NotEmpty().MaxLen(128),
		// NFKC case-folded username (IAM-013).
		field.String("username_folded").NotEmpty().MaxLen(256).Unique(),
		field.Enum("role").Values("owner", "admin", "manager", "member", "requester", "viewer", "service"),
		// Service accounts only: the ticked permission grants (IAM-072, IAM-074).
		field.Strings("permissions").Optional(),
		// argon2id PHC string (IAM-020); absent for service accounts.
		field.String("password_hash").Optional().Sensitive(),
		field.Bool("disabled").Default(false),
		field.Bool("allow_local_pairing").Default(true),
		// Bumped with role, identity and disabled-state changes (IAM-016).
		field.Int64("principal_version").Default(1),
		field.String("created_by").Optional(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now),
		field.Time("last_login_at").Optional().Nillable(),
	}
}
