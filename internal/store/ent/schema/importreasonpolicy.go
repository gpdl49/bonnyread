package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// ImportReasonPolicy is a user override of the reason class or action of one
// import rejection code (05-downloads.md DLD-084). Its id is the code. A
// missing row, or an unset field, keeps the DLD-084/DLD-085 default.
type ImportReasonPolicy struct{ ent.Schema }

func (ImportReasonPolicy) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Enum("class").Values("content_blocked", "permanent", "overridable", "transient", "needs_user", "not_wanted").Optional().Nillable(),
		field.Enum("action").Values("fail", "accept", "retry", "block", "not_wanted").Optional().Nillable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}
