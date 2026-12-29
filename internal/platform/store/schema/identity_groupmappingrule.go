package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// GroupMappingRule maps a group claim value to a role assignment (IAM-034).
// Rules are ordered per provider. They never assign Owner (IAM-036).
type GroupMappingRule struct{ ent.Schema }

func (GroupMappingRule) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // UUIDv7.
		field.Enum("provider").Values("oidc", "forward_auth").Immutable(),
		// The OIDC provider; empty for forward-auth rules.
		field.String("oidc_provider_id").Optional().Immutable(),
		field.Int("position").NonNegative(),
		field.String("claim_value").NotEmpty().MaxLen(256),
		field.Enum("role").Values("admin", "manager", "member", "requester", "viewer"),
		field.JSON("scope", AssignmentScope{}).Optional(),
	}
}

func (GroupMappingRule) Indexes() []ent.Index {
	return []ent.Index{index.Fields("provider", "oidc_provider_id", "position").Unique()}
}
