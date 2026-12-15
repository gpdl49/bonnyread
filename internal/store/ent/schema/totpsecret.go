package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// TotpSecret is a user's TOTP identity (IAM-023). An unconfirmed row is a
// pending enrolment.
type TotpSecret struct{ ent.Schema }

func (TotpSecret) Fields() []ent.Field {
	return []ent.Field{
		field.String("user_id").NotEmpty().Unique(),
		// Reversible seed; protected by database encryption at rest (D16).
		field.Bytes("secret").NotEmpty().Sensitive(),
		field.Time("confirmed_at").Optional().Nillable(),
		// Highest accepted time step; a code for this step or an earlier one
		// is refused, so a code cannot be used twice (IAM-023).
		field.Int64("last_used_step").Default(0),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}
