package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// DownloadPolicy is one time-based download policy: a condition, a scope, a
// threshold and an action (05-downloads.md §8, DLD-054–DLD-060). The JSON
// columns hold internal/domain/downloads/policy's Scope, Params and ActionParams;
// the app validates them before writing.
type DownloadPolicy struct{ ent.Schema }

func (DownloadPolicy) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(64).Immutable(),
		field.String("name").NotEmpty().MaxLen(200),
		field.Bool("enabled").Default(true),
		field.Int("priority").Default(0),
		field.Enum("condition").Values("no_progress", "metadata", "slow_speed", "slow_eta", "unregistered", "no_seeders",
			"max_age", "import_blocked", "extract_failed"),
		field.JSON("scope", json.RawMessage{}).Optional(),
		field.Int64("after_seconds").NonNegative(),
		field.JSON("params", json.RawMessage{}).Optional(),
		field.Enum("action").Values("fail", "notify", "stop", "relabel"),
		field.JSON("action_params", json.RawMessage{}).Optional(),
		// simulate records would_<action> events instead of acting (DLD-060).
		field.Bool("simulate").Default(false),
		field.Int("position").NonNegative().Default(0),
		field.Time("created_at").Default(domainNow).Immutable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}

func (DownloadPolicy) Indexes() []ent.Index {
	return []ent.Index{index.Fields("condition", "enabled")}
}

// DownloadPolicySettings is the single row of global policy settings. Its
// id is "global".
type DownloadPolicySettings struct{ ent.Schema }

func (DownloadPolicySettings) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		// simulate is global simulate mode (DLD-060).
		field.Bool("simulate").Default(false),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}

// FileContentPolicy is the file-content policy of one media kind
// (05-downloads.md §9, DLD-062). Its id is the media kind.
type FileContentPolicy struct{ ent.Schema }

func (FileContentPolicy) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(32).Immutable(),
		field.Enum("mode").Values("denylist", "allowlist").Default("denylist"),
		// rules are globs or "regex:" patterns in the Cleanuparr list format.
		field.JSON("rules", []string{}).Optional(),
		field.String("source_url").MaxLen(2048).Optional().Nillable(),
		field.Int64("refresh_seconds").NonNegative().Default(0),
		field.Enum("on_blocked").Values("skip_files", "fail_if_all", "fail_if_any").Default("skip_files"),
		field.Bool("push_to_client").Default(false),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}

// DownloadEvent is one entry of a Download's history (05-downloads.md data
// model): policy actions, simulated would_<action> decisions (DLD-060) and
// content checkpoint outcomes.
type DownloadEvent struct{ ent.Schema }

func (DownloadEvent) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.String("download_id").NotEmpty().Immutable(),
		field.Time("at").Default(domainNow).Immutable(),
		field.String("type").NotEmpty().MaxLen(64).Immutable(),
		field.String("reason").MaxLen(64).Optional().Nillable().Immutable(),
		field.String("detail").MaxLen(2048).Optional().Nillable().Immutable(),
		field.Enum("actor").Values("system", "user").Default("system").Immutable(),
		field.String("user_id").Optional().Nillable().Immutable(),
		field.JSON("data", json.RawMessage{}).Optional().Immutable(),
	}
}

func (DownloadEvent) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("download", Download.Type).Ref("events").Field("download_id").Unique().Required().Immutable(),
	}
}

func (DownloadEvent) Indexes() []ent.Index {
	return []ent.Index{index.Fields("download_id", "at")}
}

// DownloadFile is one file of a Download's payload with its content verdict
// and class (DLD-063, DLD-064).
type DownloadFile struct{ ent.Schema }

func (DownloadFile) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.String("download_id").NotEmpty().Immutable(),
		field.Int("idx").NonNegative().Immutable(),
		field.String("path").NotEmpty().MaxLen(4096),
		field.Int64("size").NonNegative().Default(0),
		field.Enum("verdict").Values("allow", "skip", "deny").Default("allow"),
		field.Enum("class").Values("media", "extra", "archive", "sample", "executable", "dangerous", "other").Default("other"),
	}
}

func (DownloadFile) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("download", Download.Type).Ref("files").Field("download_id").Unique().Required().Immutable(),
	}
}

func (DownloadFile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("download_id", "idx").Unique()}
}

// downloadPolicyEdges are the Download edges owned by the policy engine.
func downloadPolicyEdges() []ent.Edge {
	cascade := entsql.OnDelete(entsql.Cascade)
	return []ent.Edge{
		edge.To("events", DownloadEvent.Type).Annotations(cascade),
		edge.To("files", DownloadFile.Type).Annotations(cascade),
	}
}

// downloadPolicyFields are the Download columns owned by the policy engine:
// the DLD-051 clocks beyond no_progress, the speed window, the per-episode
// action record (DLD-057) and the time the download entered import_blocked.
func downloadPolicyFields() []ent.Field {
	return []ent.Field{
		field.Int64("metadata_seconds").NonNegative().Default(0),
		field.Int64("slow_seconds").NonNegative().Default(0),
		field.Int64("slow_eta_seconds").NonNegative().Default(0),
		field.Int64("unregistered_seconds").NonNegative().Default(0),
		field.Int64("no_seeders_seconds").NonNegative().Default(0),
		field.JSON("speed_window", json.RawMessage{}).Optional(),
		field.JSON("policy_episodes", []string{}).Optional(),
		field.Bool("stopped_by_policy").Default(false),
		field.Time("blocked_since").Optional().Nillable(),
	}
}
