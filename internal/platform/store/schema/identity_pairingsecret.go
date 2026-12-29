package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// PairingSecret is a single-use secret that lets a client obtain a
// credential without a password (11-api-and-clients.md §Data model):
//
//   - bootstrap: the headless first-Owner setup URL (API-100). Claiming it
//     replaces secret_hash with the hash of a short-lived setup cookie and
//     sets claimed_at; completing setup consumes it.
//   - remote: a device pairing secret created by a signed-in user (API-099),
//     with an optional 10-character entry code and permission cap.
//
// Local-endpoint pairing ids (local_pending) stay in process memory because
// they are bound to a kernel peer of this process.
type PairingSecret struct{ ent.Schema }

func (PairingSecret) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Enum("purpose").Values("bootstrap", "remote").Immutable(),
		// SHA-256 (hex) of the secret, or of the setup cookie once claimed.
		field.String("secret_hash").NotEmpty().Unique().Sensitive(),
		// SHA-256 (hex) of the normalised entry code (remote only).
		field.String("code_hash").Optional().Nillable().Unique().Sensitive().Immutable(),
		// The creating user (remote only).
		field.String("user_id").Optional().Immutable(),
		// Permission cap for the paired device (remote only); nil means none.
		field.Strings("cap").Optional().Immutable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("expires_at"),
		field.Time("claimed_at").Optional().Nillable(),
		field.Time("consumed_at").Optional().Nillable(),
	}
}

func (PairingSecret) Indexes() []ent.Index {
	return []ent.Index{index.Fields("expires_at"), index.Fields("purpose", "consumed_at")}
}
