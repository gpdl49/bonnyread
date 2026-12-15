package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// NamingAssignment is the read-only source for the one-time RootFolder
// bootstrap. Keep the table during the expand release. A follow-up can drop it
// after ensuring upgrades from the legacy schema still bootstrap their roots.
type NamingAssignment struct{ ent.Schema }

func (NamingAssignment) Fields() []ent.Field {
	return []ent.Field{
		field.Enum("scope").Values("root_folder").Immutable(),
		field.String("scope_ref").NotEmpty().Immutable(),
		field.String("scheme_id").NotEmpty(),
		field.Time("updated_at").Default(time.Now),
	}
}

func (NamingAssignment) Indexes() []ent.Index {
	return []ent.Index{index.Fields("scope", "scope_ref").Unique(), index.Fields("scheme_id")}
}
