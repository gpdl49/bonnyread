package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// LoginChallenge is the pending second sign-in step after a correct password
// for a user with TOTP (F1 step 3). It grants nothing else.
type LoginChallenge struct{ ent.Schema }

func (LoginChallenge) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // SHA-256 of the challenge.
		field.String("user_id").NotEmpty().Immutable(),
		// Carried forward by assignment changes, like sessions (F2 step 5).
		field.Int64("principal_version"),
		field.Time("expires_at").Immutable(),
		field.Int("attempts").Default(0),
	}
}

func (LoginChallenge) Indexes() []ent.Index {
	return []ent.Index{index.Fields("expires_at")}
}
