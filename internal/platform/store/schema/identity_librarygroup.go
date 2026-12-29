package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// LibraryGroup is a named set of RootFolders, the library-group dimension of
// a role assignment's scope (IAM-063). Rows inside one of its RootFolders
// belong to the group.
type LibraryGroup struct{ ent.Schema }

func (LibraryGroup) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // UUIDv7.
		field.String("name").NotEmpty().MaxLen(128),
		// NFKC case-folded name; names are unique after folding.
		field.String("name_folded").NotEmpty().MaxLen(256).Unique(),
		field.Int("version").Positive().Default(1),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now),
	}
}

// LibraryGroupMember puts one RootFolder in one LibraryGroup. Deleting either
// side removes the membership.
type LibraryGroupMember struct{ ent.Schema }

func (LibraryGroupMember) Fields() []ent.Field {
	return []ent.Field{
		field.String("library_group_id").NotEmpty().Immutable(),
		field.String("root_folder_id").NotEmpty().Immutable(),
	}
}

func (LibraryGroupMember) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("library_group", LibraryGroup.Type).Field("library_group_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("root_folder", RootFolder.Type).Field("root_folder_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (LibraryGroupMember) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("library_group_id", "root_folder_id").Unique(),
		index.Fields("root_folder_id"),
	}
}
