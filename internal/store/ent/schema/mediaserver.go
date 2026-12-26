package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// MediaServer is a Plex, Jellyfin or Emby server that people may sign in
// with (IAM-040). It holds only what media-server sign-in needs; the
// connection used for library scans and refreshes (02-domain-model.md
// DOM-111) is expected to absorb it.
type MediaServer struct{ ent.Schema }

func (MediaServer) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // UUIDv7.
		field.Enum("kind").Values("plex", "jellyfin", "emby").Immutable(),
		field.String("name").NotEmpty().MaxLen(128),
		field.String("url").NotEmpty().MaxLen(512),
		// Plex only: the server's clientIdentifier at plex.tv (IAM-041).
		field.String("machine_identifier").Optional().MaxLen(128),
		field.Enum("sign_in_policy").Values("off", "existing_users", "anyone_with_access").Default("off"),
		// Never Owner or Service (IAM-040, like OIDC rules IAM-036).
		field.Enum("default_role").Values("admin", "manager", "member", "requester", "viewer").Default("requester"),
		// Empty means every kind except adult (IAM-065, IAM-066).
		field.JSON("default_scope", AssignmentScope{}).Optional(),
		// Optional PEM CA bundle for the server's TLS (IAM-004).
		field.String("ca_certificates").Optional(),
		field.Int("version").Positive().Default(1),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now),
	}
}
