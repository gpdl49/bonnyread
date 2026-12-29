package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// ForwardAuthSettings configures forward-auth sign-in (IAM-045–IAM-049) in
// one row (id "forward_auth"). A missing row means disabled with the default
// header names. Its group rules are GroupMappingRule rows with provider
// forward_auth.
type ForwardAuthSettings struct{ ent.Schema }

func (ForwardAuthSettings) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		// Off by default; only the Owner enables it (IAM-045).
		field.Bool("enabled").Default(false),
		field.String("user_header").NotEmpty().MaxLen(128).Default("Remote-User"),
		field.String("groups_header").MaxLen(128).Default("Remote-Groups"),
		field.String("email_header").MaxLen(128).Default("Remote-Email"),
		field.String("name_header").MaxLen(128).Default("Remote-Name"),
		// match_by_username maps the user header to a human user with that
		// username when no forward_auth identity exists (IAM-047).
		field.Bool("match_by_username").Default(false),
		// JIT provisioning is off by default (IAM-047, OPN-119).
		field.Bool("jit").Default(false),
		// Never Owner or Admin (IAM-048).
		field.Enum("default_role").Values("manager", "member", "requester", "viewer").Optional().Nillable(),
		field.JSON("default_scope", AssignmentScope{}).Optional(),
		field.Int("version").Positive().Default(1),
	}
}
