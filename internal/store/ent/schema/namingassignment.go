package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// NamingAssignment selects a stored scheme for a DOM-044 level. It stands in
// for RootFolder.default_naming_scheme until DOM-098 root folders exist; an
// expand/contract migration then moves each row into that column. scheme_id
// references naming_schemes.id; the application checks it, and refuses to
// delete an assigned scheme, in the write transaction.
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
