package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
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
		// A bundled database converts in place to git on its first successful
		// fetch (PRF-015); no other change of kind is made.
		field.Enum("kind").Values("git", "local", "bundled"),
		field.Enum("conflict_strategy").Values("override", "align", "ask").Default("override"),
		field.Bool("writable").Default(false),
		field.String("pinned_commit").NotEmpty().Optional().Nillable(),
		field.JSON("applied_ops", []model.PcdAppliedOp{}).Optional(),
		// The latest update preview (PRF-094), keyed by its commit.
		field.JSON("update_preview", &model.PcdUpdatePreview{}).Optional(),
		// A monotonic fence for refreshes, including A → B → A rollbacks.
		field.Int64("pin_revision").Positive().Default(1),
		// Git lifecycle (PRF-007 to PRF-012). Null for the Local database.
		field.String("repo_url").Optional().Nillable(),
		field.String("branch").Default("main"),
		field.Enum("update_policy").Values("auto", "notify", "frozen").Default("auto"),
		field.Int("check_interval_min").Positive().Default(60),
		// Unique across databases (PRF-054), enforced by the store under
		// the database lock: expand-only migrations cannot add a unique
		// index to an existing table. Null until assigned.
		field.Int("priority").Optional().Nillable(),
		field.String("remote_head").Optional().Nillable(),
		field.Time("checked_at").Optional().Nillable(),
		// pcd.json at the pin and the schema dependency it resolved.
		field.Text("manifest").Optional().Nillable(),
		field.String("schema_version").Optional().Nillable(),
		// The extension schema tag the pin resolved; null means the
		// database is Profilarr-compatible (PRF-067, PRF-068).
		field.String("extension_version").Optional().Nillable(),
		field.Enum("health").Values("ok", "update_blocked", "error").Default("ok"),
		field.Text("last_error").Optional().Nillable(),
		// The access token sent as basic auth x-access-token:<token> when
		// the remote refuses anonymous access (PRF-007). Write-only over the
		// API and redacted everywhere (IAM-006).
		field.String("access_token").Optional().Nillable().Sensitive(),
		// The commit identity of published op files (PRF-057).
		field.String("git_author_name").Optional().Nillable(),
		field.String("git_author_email").Optional().Nillable(),
	)
}

// PcdEvent records one change to a database's entities or patches: a merge
// outcome, an upstream rename or detach, an applied or failed pull, a
// publish (07-profiles §4 PcdEvent).
type PcdEvent struct{ ent.Schema }

func (PcdEvent) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("database_id").Immutable(),
		field.Int64("pull_id").Optional().Nillable(),
		field.Int64("entity_id").Optional().Nillable().Immutable(),
		// The patch is not a foreign key: satisfied patches are deleted.
		field.Int64("patch_id").Optional().Nillable().Immutable(),
		field.Enum("type").Values("applied", "satisfied", "rebased", "aligned", "pending", "resolved", "detached",
			"renamed", "published", "pull_failed", "publish_failed", "created", "deleted").Immutable(),
		field.JSON("detail", map[string]any{}).Optional().Immutable(),
		field.Time("at").Default(domainNow).Immutable(),
	}
}

func (PcdEvent) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("database", PcdDatabase.Type).Field("database_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("pull", PcdPull.Type).Field("pull_id").Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("entity", PcdEntity.Type).Field("entity_id").Unique().Immutable().
			Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (PcdEvent) Indexes() []ent.Index {
	return []ent.Index{index.Fields("database_id", "id"), index.Fields("entity_id"), index.Fields("pull_id")}
}

// PcdPull records one pull attempt (07-profiles §4 PcdPull, PRF-024).
type PcdPull struct{ ent.Schema }

func (PcdPull) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("database_id").Immutable(),
		field.String("from_commit").Optional().Nillable(),
		field.String("to_commit").Optional().Nillable(),
		field.Enum("trigger").Values("schedule", "manual", "link", "bootstrap", "publish").Immutable(),
		field.Enum("status").Values("running", "applied", "no_change", "blocked", "failed"),
		// Counts by outcome, the failing file and error, and renames.
		field.JSON("stats", model.PcdPullStats{}).Optional(),
		field.Time("started_at").Default(domainNow).Immutable(),
		field.Time("finished_at").Optional().Nillable(),
	}
}

func (PcdPull) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("database", PcdDatabase.Type).Field("database_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (PcdPull) Indexes() []ent.Index {
	return []ent.Index{index.Fields("database_id", "started_at")}
}

// PcdBlob is one content-addressed file of a stored PCD tree (PRF-018).
type PcdBlob struct{ ent.Schema }

func (PcdBlob) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").StorageKey("sha256").NotEmpty().Immutable(),
		field.Bytes("content").Immutable(),
	}
}

// PcdTreeFile lists one file of a stored tree: a database's tree at its pin
// or a schema dependency's tree at url@tag (PRF-011, PRF-018).
type PcdTreeFile struct{ ent.Schema }

func (PcdTreeFile) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Enum("owner").Values("database", "dependency").Immutable(),
		// The database id, or the dependency's canonical url@tag.
		field.String("owner_key").NotEmpty().Immutable(),
		field.String("commit").NotEmpty().Immutable(),
		field.String("path").NotEmpty().Immutable(),
		field.String("blob_id").NotEmpty().Immutable(),
	}
}

func (PcdTreeFile) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("blob", PcdBlob.Type).Field("blob_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (PcdTreeFile) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("owner", "owner_key", "commit", "path").Unique(),
		index.Fields("blob_id"),
	}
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
		// Problems found decoding upstream content (PRF-025).
		field.JSON("problems", []model.PcdProblem{}).Optional(),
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
