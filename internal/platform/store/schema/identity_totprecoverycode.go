package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// TotpRecoveryCode is one single-use recovery code, stored as a SHA-256 hash
// of an 80-bit random code (IAM-023).
type TotpRecoveryCode struct{ ent.Schema }

func (TotpRecoveryCode) Fields() []ent.Field {
	return []ent.Field{
		field.String("user_id").NotEmpty(),
		field.String("code_hash").NotEmpty().Sensitive(),
		field.Time("used_at").Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

func (TotpRecoveryCode) Indexes() []ent.Index {
	return []ent.Index{index.Fields("user_id", "code_hash").Unique()}
}
