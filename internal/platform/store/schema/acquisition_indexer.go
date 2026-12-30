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

type Indexer struct{ ent.Schema }

func (Indexer) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("name").NotEmpty(),
		field.String("proxy_id").Optional().Nillable(),
		field.String("solver_id").Optional().Nillable(),
		field.Enum("driver").Values("newznab", "torznab", "cardigann", "native", "rss"),
		field.String("base_url").NotEmpty(),
		field.String("api_key").Sensitive().Default(""),
		field.Bool("enable_interactive_search").Default(true),
		field.Bool("enable_auto_search").Default(true),
		field.Bool("enable_rss").Default(false),
		field.Int("priority").Min(1).Max(50).Default(25),
		field.JSON("movie_categories", []int{}),
		field.JSON("tv_categories", []int{}).Optional(),
		field.JSON("torrent_policy", &model.TorrentPolicy{}).Optional(),
		field.String("download_client_hint").Optional().Nillable(),
		field.JSON("tags", []string{}),
		field.JSON("search_parameters", map[string][]string{}),
		field.JSON("limits", model.Limits{}),
		field.Int("rss_interval_minutes").Min(10).Default(15),
		field.Int("version").Positive().Default(1),
		// definition_id names the Cardigann definition (file name without
		// .yml) resolved from the active definition sets (ACQ-054), or the
		// native driver id.
		field.String("definition_id").Default(""),
		// settings holds the Cardigann definition's, native driver's or rss
		// driver's user settings, including credentials, so it is never
		// serialised to API responses.
		field.JSON("settings", map[string]string{}).Sensitive().Optional(),
		// definition_pin is a body sha256; empty follows the active set (ACQ-053).
		field.String("definition_pin").Default(""),
		// irc_definition_id is the autobrr identifier of the indexer's IRC
		// definition; set means the IRC facet is available (03-acquisition
		// §18). irc_settings holds that definition's settings that the
		// Cardigann settings do not already provide (passkey, rsskey, ...);
		// announce templates read both (ACQ-005).
		field.String("irc_definition_id").Default(""),
		field.Bool("enable_irc").Default(false),
		field.JSON("irc_settings", map[string]string{}).Sensitive().Optional(),
	}
}

func (Indexer) Edges() []ent.Edge {
	cascade := entsql.OnDelete(entsql.Cascade)
	return []ent.Edge{
		edge.To("state", IndexerState.Type).Unique().Annotations(cascade),
		edge.To("hinted_client", TorrentClient.Type).Field("download_client_hint").Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("releases", IndexerDiscoveredRelease.Type).Annotations(cascade),
		edge.To("searches", IndexerSearch.Type).Annotations(cascade),
		edge.To("irc_channels", IrcChannel.Type).Annotations(cascade),
	}
}

type IndexerState struct{ ent.Schema }

func (IndexerState) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		field.JSON("caps", model.Caps{}).Optional(),
		field.Time("caps_fetched_at").Optional().Nillable(),
		field.JSON("facets", map[string]model.FacetState{}).Optional(),
		field.Int64("cooldown_ms").Default(0),
		field.String("rss_guid").Default(""),
		field.Time("rss_published_at").Optional().Nillable(),
		field.Bool("rss_gap").Default(false),
		// definition_used is the sha256 of the Cardigann body in use.
		field.String("definition_used").Default(""),
		field.Time("definition_changed_at").Optional().Nillable(),
	}
}

func (IndexerState) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("state").Field("indexer_id").Unique().Required().Immutable()}
}

type IndexerDiscoveredRelease struct{ ent.Schema }

func (IndexerDiscoveredRelease) Fields() []ent.Field {
	return []ent.Field{
		field.String("indexer_id").Immutable(),
		field.String("release_key").Immutable(),
		field.Time("discovered_at").Default(time.Now).Immutable(),
		field.JSON("release", model.IndexerRelease{}).Immutable(),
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
		field.JSON("outcome", model.Outcome{}),
		field.Time("expires_at").Immutable(),
	}
}

func (IndexerSearch) Edges() []ent.Edge {
	return []ent.Edge{edge.From("indexer", Indexer.Type).Ref("searches").Field("indexer_id").Unique().Required().Immutable()}
}

func (IndexerSearch) Indexes() []ent.Index {
	return []ent.Index{index.Fields("search_id", "indexer_id").Unique(), index.Fields("expires_at")}
}
