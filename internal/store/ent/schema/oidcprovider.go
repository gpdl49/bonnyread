package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// OIDCClaimMap holds dotted claim paths (IAM-033).
type OIDCClaimMap struct {
	Username      string `json:"username"`
	DisplayName   string `json:"displayName"`
	Email         string `json:"email"`
	EmailVerified string `json:"emailVerified"`
	Groups        string `json:"groups,omitempty"`
}

// AssignmentScope is the scope of a default or rule assignment (IAM-063).
type AssignmentScope struct {
	Kinds         []string `json:"kinds,omitempty"`
	Adult         bool     `json:"adult,omitempty"`
	LibraryGroups []string `json:"libraryGroups,omitempty"`
	Ownership     string   `json:"ownership,omitempty"`
}

// OIDCProvider is a configured OpenID Connect provider (IAM-030).
type OIDCProvider struct{ ent.Schema }

func (OIDCProvider) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // UUIDv7.
		field.String("slug").NotEmpty().MaxLen(64).Unique(),
		field.String("display_name").NotEmpty().MaxLen(128),
		field.String("issuer").NotEmpty().MaxLen(512),
		field.String("client_id").NotEmpty().MaxLen(512),
		field.String("client_secret").Optional().Sensitive(),
		field.Strings("scopes"),
		field.JSON("claim_map", OIDCClaimMap{}),
		// Optional PEM CA bundle for the provider's TLS (IAM-004).
		field.String("ca_certificates").Optional(),
		// Empty means none: a login with no matching rule is denied (IAM-035).
		field.Enum("default_role").Values("admin", "manager", "member", "requester", "viewer").Optional().Nillable(),
		field.JSON("default_scope", AssignmentScope{}).Optional(),
		field.Bool("jit").Default(true),
		field.Int("version").Positive().Default(1),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now),
	}
}
