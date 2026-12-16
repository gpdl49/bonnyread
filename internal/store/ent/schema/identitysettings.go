package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// IdentitySettings holds Owner-only identity settings in one row (id
// "identity"). A missing row means the defaults.
type IdentitySettings struct{ ent.Schema }

func (IdentitySettings) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		// breached_password_online enables the HIBP k-anonymity range check
		// (IAM-022) in addition to the bundled list. Off by default.
		field.Bool("breached_password_online").Default(false),
		field.Int("version").Positive().Default(1),
	}
}
