package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// RoleAssignment grants a built-in role to a user within a scope (IAM-063):
// `(user, role, scope, source)`. A user's effective permissions are the union
// over its assignments, each limited to its own scope.
//
// The scope's kind dimension is stored as `kinds` plus `adult`: an empty
// `kinds` list means every media kind except adult, and adult content is
// included only when `adult` is set (IAM-066). `library_groups` lists
// LibraryGroup ids; empty means every group.
type RoleAssignment struct{ ent.Schema }

func (RoleAssignment) Fields() []ent.Field {
	return []ent.Field{
		field.String("user_id").NotEmpty().Immutable(),
		field.Enum("role").Values("owner", "admin", "manager", "member", "requester", "viewer", "service").Immutable(),
		field.Enum("source").Values("manual", "oidc_group", "forward_auth_group", "media_server_default").Immutable(),
		field.Strings("kinds").Optional(),
		field.Bool("adult").Default(false),
		field.Strings("library_groups").Optional(),
		// Applies to request and issue resources; absent means any.
		field.Enum("ownership").Values("own", "any").Optional().Nillable(),
		// For oidc_group and forward_auth_group assignments: the OIDC
		// provider and the rule that produced it (empty for the provider's
		// default role). Group sync replaces only these (IAM-034).
		field.String("source_provider_id").Optional().Immutable(),
		field.String("source_rule_id").Optional().Immutable(),
		field.String("created_by").Optional().Immutable(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

func (RoleAssignment) Indexes() []ent.Index {
	return []ent.Index{index.Fields("user_id")}
}
