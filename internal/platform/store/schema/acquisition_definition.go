package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// DefinitionFeed is one source of runtime-fetched indexer definitions
// (03-acquisition §4.2, ACQ-041). The id is the feed name. With follow set,
// the update job resolves ref and records the commit and tree it activated in
// pinned_commit and pinned_tree; otherwise an administrator sets them and the
// job fetches exactly that commit.
type DefinitionFeed struct{ ent.Schema }

func (DefinitionFeed) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Enum("kind").Values("cardigann", "irc", "ddl").Immutable(),
		field.String("repo_url").NotEmpty(),
		field.String("path").NotEmpty(),
		field.Int("schema_version").Optional().Nillable(),
		field.String("ref").NotEmpty(),
		field.Bool("follow").Default(false),
		field.Int("precedence").Default(0),
		field.Bool("enabled").Default(true),
		// Empty until a followed feed first resolves.
		field.String("pinned_commit"),
		field.String("pinned_tree"),
		field.Int64("active_set_id").Optional().Nillable(),
		field.Time("last_checked").Optional().Nillable(),
		field.String("last_error").Default(""),
		field.Int("version").Positive().Default(1),
	}
}

func (DefinitionFeed) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("active_set", DefinitionSet.Type).Field("active_set_id").Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

// DefinitionSet is one fetched commit of a feed. Bodies are stored in the
// database, never in a node-local directory (ACQ-039).
type DefinitionSet struct{ ent.Schema }

func (DefinitionSet) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.String("feed_id").Immutable(),
		field.String("commit").Immutable(),
		field.String("tree").Immutable(),
		field.Time("fetched_at").Default(func() time.Time { return time.Now().UTC() }).Immutable(),
		// A pruned set holds only the bodies indexers still need (ACQ-053).
		field.Enum("status").Values("staged", "active", "retired", "pruned").Default("staged"),
		field.JSON("report", model.DefinitionReport{}),
	}
}

func (DefinitionSet) Indexes() []ent.Index {
	return []ent.Index{index.Fields("feed_id", "commit").Unique(), index.Fields("feed_id", "status")}
}

func (DefinitionSet) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("definitions", Definition.Type).Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

// Definition is one file of a set, keyed by its file name without extension.
type Definition struct{ ent.Schema }

func (Definition) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("set_id").Immutable(),
		field.String("def_id").NotEmpty().Immutable(),
		field.String("sha256").NotEmpty().Immutable(),
		field.Text("body").Immutable(),
		field.Bool("valid").Immutable(),
		field.JSON("meta", model.DefinitionMeta{}).Immutable(),
	}
}

func (Definition) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("set", DefinitionSet.Type).Ref("definitions").Field("set_id").Unique().Required().Immutable(),
	}
}

func (Definition) Indexes() []ent.Index {
	return []ent.Index{index.Fields("set_id", "def_id").Unique(), index.Fields("sha256"), index.Fields("def_id")}
}
