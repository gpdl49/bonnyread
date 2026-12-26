package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Identity is a linked external login method of a user (IAM-011): OIDC
// (`oidc:<issuer>`), and later `forward_auth`, `plex`, `jellyfin` and `emby`.
// Password, TOTP and local OS identities keep their own tables.
type Identity struct{ ent.Schema }

func (Identity) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // UUIDv7.
		field.String("user_id").NotEmpty().Immutable(),
		field.String("provider").NotEmpty().MaxLen(512).Immutable(),
		field.String("subject").NotEmpty().MaxLen(512).Immutable(),
		// The OIDC provider row that verified it, when provider is oidc:*.
		field.String("oidc_provider_id").Optional().Immutable(),
		// Last claims snapshot, limited to mapped claims (no tokens).
		field.JSON("claims", map[string]any{}).Optional(),
		field.Bool("disabled").Default(false),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("last_verified_at").Optional().Nillable(),
	}
}

func (Identity) Indexes() []ent.Index {
	return []ent.Index{index.Fields("provider", "subject").Unique(), index.Fields("user_id")}
}
