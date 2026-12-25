package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
)

// The definition tables hold runtime-fetched indexer definitions (03-acquisition
// §4, §18; OPN-001). Bodies are fetched by each installation and never
// shipped (ACQ-038); they live in the database (ACQ-039), deduplicated by
// sha256 across retained sets.

// DefinitionFeed is one definition source pinned to a commit and the Git tree
// of its path (ACQ-041). The active set is the feed's set with status active.
type DefinitionFeed struct{ ent.Schema }

func (DefinitionFeed) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("name").NotEmpty().Unique().Immutable(),
		field.Enum("kind").Values("cardigann").Immutable(),
		field.String("repository").NotEmpty(),
		field.String("path").NotEmpty(),
		field.Int("schema_version").Positive(),
		field.String("pinned_commit").NotEmpty(),
		field.String("pinned_tree").NotEmpty(),
		field.Bool("enabled").Default(true),
		field.Int("precedence").Default(0),
		field.String("proxy_id").Optional().Nillable(),
		field.Time("last_checked_at").Optional().Nillable(),
		// A fixed failure code from the last update attempt; empty after success.
		field.String("last_error").Default(""),
		field.Int("version").Positive().Default(1),
	)
}

func (DefinitionFeed) Edges() []ent.Edge {
	return []ent.Edge{edge.To("sets", DefinitionSet.Type).Annotations(entsql.OnDelete(entsql.Cascade))}
}

// DefinitionSet is the validated content of a feed at one commit (ACQ-045).
type DefinitionSet struct{ ent.Schema }

func (DefinitionSet) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("feed_id").Immutable(),
		field.String("commit").NotEmpty().Immutable(),
		field.String("tree").NotEmpty().Immutable(),
		field.Time("fetched_at").Default(func() time.Time { return time.Now().UTC() }).Immutable(),
		field.Time("activated_at").Optional().Nillable(),
		field.Enum("status").Values("staged", "active", "retired").Default("staged"),
		field.JSON("report", feed.Report{}),
	}
}

func (DefinitionSet) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("feed", DefinitionFeed.Type).Ref("sets").Field("feed_id").Unique().Required().Immutable(),
		edge.To("definitions", Definition.Type).Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (DefinitionSet) Indexes() []ent.Index {
	return []ent.Index{index.Fields("feed_id", "commit").Unique(), index.Fields("feed_id", "status")}
}

// Definition is one file of a set. An invalid file keeps its report entry
// but has no body; the set carries the previous valid body forward instead
// (ACQ-048), marked by carried_from.
type Definition struct{ ent.Schema }

func (Definition) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("set_id").Immutable(),
		field.String("def_id").NotEmpty().Immutable(),
		field.String("sha256").NotEmpty().Immutable(),
		field.JSON("meta", feed.Meta{}).Immutable(),
		// The commit of the set whose valid body this row carries after the
		// file failed validation at this set's commit.
		field.String("carried_from").Optional().Nillable().Immutable(),
	}
}

func (Definition) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("set", DefinitionSet.Type).Ref("definitions").Field("set_id").Unique().Required().Immutable(),
	}
}

func (Definition) Indexes() []ent.Index {
	return []ent.Index{index.Fields("set_id", "def_id").Unique(), index.Fields("sha256")}
}

// DefinitionBody is a definition body keyed by its sha256.
type DefinitionBody struct{ ent.Schema }

func (DefinitionBody) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // sha256 hex
		field.Text("body").Immutable(),
	}
}
