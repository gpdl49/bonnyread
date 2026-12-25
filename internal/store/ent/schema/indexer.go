package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

type Indexer struct{ ent.Schema }

func (Indexer) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("name").NotEmpty(),
		field.String("proxy_id").Optional().Nillable(),
		field.String("solver_id").Optional().Nillable(),
		field.Enum("driver").Values("newznab", "torznab", "cardigann"),
		field.String("base_url").NotEmpty(),
		field.String("api_key").Sensitive().Default(""),
		field.Bool("enable_interactive_search").Default(true),
		field.Bool("enable_auto_search").Default(true),
		field.Bool("enable_rss").Default(false),
		field.Int("priority").Min(1).Max(50).Default(25),
		field.JSON("movie_categories", []int{}),
		field.JSON("tags", []string{}),
		field.JSON("search_parameters", map[string][]string{}),
		field.JSON("limits", acquisition.Limits{}),
		field.Int("rss_interval_minutes").Min(10).Default(15),
		field.Int("version").Positive().Default(1),
		// Cardigann driver: the definition id in the active feed set and the
		// values of its settings (secret, never returned).
		field.String("definition_id").Optional().Nillable(),
		field.JSON("definition_settings", map[string]string{}).Optional().Sensitive(),
	}
}

func (Indexer) Edges() []ent.Edge {
	cascade := entsql.OnDelete(entsql.Cascade)
	return []ent.Edge{
		edge.To("state", IndexerState.Type).Unique().Annotations(cascade),
		edge.To("schedule", IndexerSchedule.Type).Unique().Annotations(cascade),
		edge.To("usage", IndexerUsage.Type).Annotations(cascade),
		edge.To("releases", IndexerDiscoveredRelease.Type).Annotations(cascade),
		edge.To("searches", IndexerSearch.Type).Annotations(cascade),
		edge.To("session", IndexerSession.Type).Unique().Annotations(cascade),
	}
}

// IndexerSession holds a tracker login session (03-acquisition §18
// IndexerSession, ACQ-120): the cookies from the last login, secret.
type IndexerSession struct{ ent.Schema }

func (IndexerSession) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		field.JSON("cookies", []acquisition.SessionCookie{}).Sensitive(),
		field.Time("obtained_at"),
	}
}

func (IndexerSession) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("session").Field("indexer_id").Unique().Required().Immutable()}
}

type IndexerState struct{ ent.Schema }

func (IndexerState) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		field.JSON("caps", acquisition.Caps{}).Optional(),
		field.Time("caps_fetched_at").Optional().Nillable(),
		field.JSON("facets", map[string]acquisition.FacetState{}).Optional(),
		field.Int64("next_slot_ms").Default(0),
		field.Int64("cooldown_ms").Default(0),
		field.String("rss_guid").Default(""),
		field.Time("rss_published_at").Optional().Nillable(),
		field.Bool("rss_gap").Default(false),
	}
}

func (IndexerState) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("state").Field("indexer_id").Unique().Required().Immutable()}
}

type IndexerSchedule struct{ ent.Schema }

func (IndexerSchedule) Fields() []ent.Field {
	return []ent.Field{field.String("indexer_id").Immutable(), field.Time("next_at")}
}

func (IndexerSchedule) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("schedule").Field("indexer_id").Unique().Required().Immutable()}
}

func (IndexerSchedule) Indexes() []ent.Index {
	return []ent.Index{index.Fields("next_at")}
}

type IndexerUsage struct{ ent.Schema }

func (IndexerUsage) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		field.String("kind").Immutable(),
		field.Int64("window_seconds").Immutable(),
		field.Int64("bucket").Immutable(),
		field.Int("used").Default(0),
		field.Int("non_rss_used").Default(0),
	}
}

func (IndexerUsage) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("usage").Field("indexer_id").Unique().Required().Immutable()}
}

func (IndexerUsage) Indexes() []ent.Index {
	return []ent.Index{index.Fields("indexer_id", "kind", "window_seconds", "bucket").Unique()}
}

type IndexerDiscoveredRelease struct{ ent.Schema }

func (IndexerDiscoveredRelease) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		field.String("release_key").Immutable(),
		field.Time("discovered_at").Default(time.Now).Immutable(),
		field.JSON("release", acquisition.Release{}).Immutable(),
		field.JSON("verdicts", map[int]model.Release{}).Optional(),
	}
}

func (IndexerDiscoveredRelease) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("releases").Field("indexer_id").Unique().Required().Immutable()}
}

func (IndexerDiscoveredRelease) Indexes() []ent.Index {
	return []ent.Index{index.Fields("indexer_id", "release_key").Unique(), index.Fields("discovered_at")}
}

type IndexerSearch struct{ ent.Schema }

func (IndexerSearch) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		field.String("search_id").Immutable(),
		field.JSON("releases", []model.Release{}),
		field.JSON("outcome", acquisition.Outcome{}),
		field.Time("expires_at").Immutable(),
	}
}

func (IndexerSearch) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("searches").Field("indexer_id").Unique().Required().Immutable()}
}

func (IndexerSearch) Indexes() []ent.Index {
	return []ent.Index{index.Fields("search_id", "indexer_id").Unique(), index.Fields("expires_at")}
}
