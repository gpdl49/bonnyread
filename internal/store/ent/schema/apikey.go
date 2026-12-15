package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// APIKey is an automation credential `brk_<id>_<secret>` (IAM-050, IAM-051).
// Only the SHA-256 of the 256-bit secret is stored.
type APIKey struct{ ent.Schema }

func (APIKey) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // The <id> part, for O(1) lookup.
		field.String("user_id").NotEmpty().Immutable(),
		field.String("name").NotEmpty().MaxLen(64),
		field.Bytes("secret_hash").NotEmpty().Sensitive().Immutable(),
		field.String("hint").NotEmpty().Immutable(),
		field.Strings("permissions").Immutable(),
		// The owner's principal_version the key is valid at; an older value
		// is refused. Assignment changes carry valid keys forward (F2 step 5).
		field.Int64("principal_version"),
		field.String("created_by").Optional().Immutable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("last_used_at").Optional().Nillable(),
		field.Time("expires_at").Optional().Nillable().Immutable(),
		field.Time("revoked_at").Optional().Nillable(),
	}
}

func (APIKey) Indexes() []ent.Index {
	return []ent.Index{index.Fields("user_id")}
}
