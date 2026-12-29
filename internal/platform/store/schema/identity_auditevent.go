package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// AuditEvent is one append-only audit record (IAM-090). The application only
// inserts rows and prunes by age (IAM-092); no operation updates them.
type AuditEvent struct{ ent.Schema }

func (AuditEvent) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // UUIDv7.
		field.Time("at").Default(time.Now).Immutable(),
		field.String("actor_user_id").Optional().Immutable(),
		field.String("actor_credential_id").Optional().Immutable(),
		field.Enum("actor_credential_kind").Values("session", "api_key", "device", "forward_auth").Optional().Immutable(),
		field.String("actor_system").Optional().Immutable(),
		field.String("action").NotEmpty().Immutable(),
		field.String("operation_id").Optional().Immutable(),
		field.String("target_type").Optional().Immutable(),
		field.String("target_id").Optional().Immutable(),
		field.String("target_name").Optional().Immutable(),
		field.JSON("diff", map[string]any{}).Optional().Immutable(),
		field.String("ip").Optional().Immutable(),
		field.String("user_agent").Optional().Immutable(),
		field.String("request_id").Optional().Immutable(),
		field.Enum("outcome").Values("ok", "denied", "error").Immutable(),
	}
}

func (AuditEvent) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("at"),
		index.Fields("actor_user_id", "at"),
		index.Fields("target_type", "target_id", "at"),
	}
}
