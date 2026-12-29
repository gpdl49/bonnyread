package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// LocalOSIdentity links a machine-scoped kernel principal to a human user.
type LocalOSIdentity struct{ ent.Schema }

func (LocalOSIdentity) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("user_id").NotEmpty().Immutable(),
	}
}

// DeviceCredential stores the verifier for a native device bearer.
type DeviceCredential struct{ ent.Schema }

func (DeviceCredential) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("user_id").NotEmpty().Immutable(),
		field.String("name").NotEmpty().MaxLen(64).Immutable(),
		field.Bytes("secret_hash").NotEmpty().Sensitive().Immutable(),
		field.String("hint").NotEmpty().Immutable(),
		field.Int64("principal_version"),
		// Optional permission cap (IAM-051, API-099); nil means the user's
		// full effective permissions.
		field.Strings("cap").Optional().Immutable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("last_used_at"),
		field.Time("revoked_at").Optional().Nillable(),
	}
}

func (DeviceCredential) Indexes() []ent.Index {
	return []ent.Index{index.Fields("user_id")}
}
