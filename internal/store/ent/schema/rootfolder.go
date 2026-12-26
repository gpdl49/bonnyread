package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// RootFolder owns the absolute path of a root. Catalog media paths are relative
// to the stable root ID.
type RootFolder struct{ ent.Schema }

func (RootFolder) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("path").NotEmpty().Unique(),
		field.Enum("media_kind").Values("movie", "tv", "music", "book", "adult", "comic").Immutable(),
		// Reserved for a nullable FK once SlotDefinition exists.
		field.String("slot_definition_id").Optional().Nillable(),
		field.UUID("marker", uuid.UUID{}).Unique().Immutable(),
		field.Bool("auto_add").Default(false),
		field.String("default_naming_scheme_id").Optional().Nillable(),
		field.Bool("read_only").Default(false).Immutable(),
		field.Bool("default_import").Default(false).Immutable(),
		// Configured adoption roots may be mounted read-only during upgrade.
		field.Bool("legacy_unmarked").Default(false),
		// Unused: the payload decides the transfer order (06-import.md
		// IMP-049) and each file records the method it used (IMP-055). The
		// API still reports copy, the verified-copy fallback.
		field.Enum("import_method").Values("copy").Default("copy").Immutable(),
		field.Bool("verify_hash").Default(true).Immutable(),
		field.Int("version").Positive().Default(1),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

func (RootFolder) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("default_naming_scheme", NamingScheme.Type).Field("default_naming_scheme_id").
			Unique().Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (RootFolder) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("media_kind").Unique().Annotations(entsql.IndexWhere("default_import")),
		index.Fields("default_naming_scheme_id"),
	}
}

// RootFolderBootstrap records the one-time move from environment configuration
// to the catalog, even if all configured roots are subsequently deleted.
type RootFolderBootstrap struct{ ent.Schema }

func (RootFolderBootstrap) Fields() []ent.Field {
	return []ent.Field{field.Int("id").Immutable()}
}
