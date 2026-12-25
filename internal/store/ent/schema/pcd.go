package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/store/model"
)

// The PCD tables hold linked profile database pins, entity identities,
// upstream path documents and structured patches (07-profiles §4).

// PcdDatabase is a linked profile database (07-profiles §4 PcdDatabase).
type PcdDatabase struct{ ent.Schema }

func (PcdDatabase) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("name").NotEmpty().Unique(),
		field.String("short_name").NotEmpty().Unique(),
		field.Enum("kind").Values("git", "local", "bundled").Immutable(),
		field.Enum("conflict_strategy").Values("override", "align", "ask").Default("override"),
		field.Bool("writable").Default(false),
		field.String("pinned_commit").NotEmpty().Optional().Nillable(),
		field.JSON("applied_ops", []model.PcdAppliedOp{}).Optional(),
		// A monotonic fence for refreshes, including A → B → A rollbacks.
		field.Int64("pin_revision").Positive().Default(1),
	)
}

// PcdEntity is the stable identity of one profile aggregate (PRF-022). Its id
// is what every reference points at and survives upstream renames.
type PcdEntity struct{ ent.Schema }

func (PcdEntity) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("database_id").Immutable(),
		field.Enum("kind").Values("regex", "custom_format", "quality_profile", "delay_profile", "naming",
			"media_settings", "quality_size", "test_entity", "autograb_rule").Immutable(),
		field.String("name").NotEmpty(),
		field.String("name_fold").NotEmpty(),
		field.Enum("origin").Values("upstream", "local", "detached").Default("upstream"),
		field.Bool("upstream_present").Default(true),
		// Bumped by every committed patch or upstream change, so writers can
		// detect a write prepared against an older state.
		field.Int64("revision").Positive().Default(1),
		// The upstream doc as a canonical JSON object from path text
		// (merge.Path) to canonical value; null when upstream has none.
		field.Text("upstream_doc").Optional().Nillable(),
	)
}

func (PcdEntity) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("database", PcdDatabase.Type).Field("database_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (PcdEntity) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("database_id", "kind", "name").Unique(),
		index.Fields("database_id", "kind", "name_fold"),
	}
}

// PcdPatch is one structured user override or draft on one path of one
// entity (PRF-032). base, value and pending_upstream hold canonical JSON as
// text, never a JSON column type, so the canonical encoding (key order,
// number literals) survives both engines; NULL means absent, which differs
// from the JSON literal null.
type PcdPatch struct{ ent.Schema }

func (PcdPatch) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("entity_id").Immutable(),
		field.Enum("layer").Values("local", "draft").Immutable(),
		field.Enum("op").Values("create", "set", "add", "remove", "delete"),
		field.String("path").NotEmpty().Immutable(),
		field.Text("base").Optional().Nillable(),
		field.Text("value").Optional().Nillable(),
		field.Enum("state").Values("active", "pending", "published").Default("active"),
		field.Enum("conflict_reason").Values("guard_mismatch", "duplicate_key", "missing_target").Optional().Nillable(),
		field.Text("pending_upstream").Optional().Nillable(),
		// PRF-070: never emitted on publish.
		field.Bool("local_only").Default(false),
		field.String("author_id").Optional().Nillable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}

func (PcdPatch) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("entity", PcdEntity.Type).Field("entity_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("author", User.Type).Field("author_id").Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (PcdPatch) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("entity_id", "layer", "path").Unique(),
		index.Fields("state"),
		index.Fields("author_id"),
	}
}
