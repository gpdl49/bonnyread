package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/store/model"
)

// BacklogRule decides which wanted (item, slot) pairs the backlog lane of
// the search queue searches, and how fast (05-downloads.md DLD-113–DLD-117).
// Its timer is the schedule row backlog:rule:<id> (PLT-046), owned by the
// rule.
type BacklogRule struct{ ent.Schema }

func (BacklogRule) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("name").NotEmpty().Unique(),
		field.Bool("enabled").Default(true),
		// Optional narrowing before the filter runs.
		field.Enum("media_kind").Values("tv", "movie", "music", "book", "adult", "comic").Optional().Nillable(),
		field.String("slot_definition_id").Optional().Nillable(),
		// Which wanted reasons are candidates: missing, cutoff_unmet,
		// cf_below_cutoff (DLD-113).
		field.Strings("reasons"),
		field.JSON("filter", &model.FilterNode{}).Optional(),
		field.Enum("selector").Values("balanced_weighted", "oldest_search_first", "newest_first", "lowest_score", "random").
			Default("balanced_weighted"),
		field.Int("batch").Positive().Default(1),
		field.Int("interval_s").Positive().Default(600),
		field.Int("min_cycle_s").NonNegative().Default(7*24*3600),
		field.Int("post_release_grace_s").NonNegative().Default(6*3600),
		field.Int("active_download_cap").NonNegative().Default(3),
		// The rule's current cycle (DLD-116): a pair is searched at most once
		// per cycle; a new cycle starts when the pool is exhausted and
		// min_cycle_s has passed since cycle_started_at.
		field.Int64("cycle").Positive().Default(1),
		field.Time("cycle_started_at").Default(domainNow),
		field.Time("last_run_at").Optional().Nillable(),
		field.Int64("version").Positive().Default(1),
	)
}

func (BacklogRule) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (BacklogRule) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"backlog_rule_batch":    "batch >= 1",
		"backlog_rule_interval": "interval_s >= 60",
		"backlog_rule_selector": "selector IN ('balanced_weighted', 'oldest_search_first', 'newest_first', 'lowest_score', 'random')",
	})}
}

// SearchIntent is one queued "search for this item and slot" request
// (DLD-110). The scheduler dispatches it under the queue lease and stores
// the search it started.
type SearchIntent struct{ ent.Schema }

func (SearchIntent) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("item_id").Immutable(),
		field.String("slot_definition_id").NotEmpty().Immutable(),
		field.Enum("lane").Values("user", "redownload", "added", "backlog").Immutable(),
		field.String("reason").Default(""),
		field.Time("not_before").Optional().Nillable(),
		// item:slot:lane while the intent is queued or dispatched; cleared
		// when it ends so a new intent can take the key (DLD-110).
		field.String("dedupe_key").Optional().Nillable(),
		field.String("created_by").Optional().Nillable(),
		field.Int64("rule_id").Optional().Nillable(),
		field.Enum("state").Values("queued", "dispatched", "done", "dropped").Default("queued"),
		field.String("search_id").Optional().Nillable(),
		field.Time("dispatched_at").Optional().Nillable(),
		field.Time("finished_at").Optional().Nillable(),
		field.JSON("outcome", &model.SearchOutcome{}).Optional(),
	)
}

func (SearchIntent) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item", Item.Type).Field("item_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("creator", User.Type).Field("created_by").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.To("rule", BacklogRule.Type).Field("rule_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (SearchIntent) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("dedupe_key").Unique().Annotations(entsql.IndexWhere("dedupe_key IS NOT NULL")),
		index.Fields("state", "lane", "id"),
		index.Fields("search_id"),
	}
}

func (SearchIntent) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"search_intent_open_key": "((state IN ('queued', 'dispatched')) = (dedupe_key IS NOT NULL))",
	})}
}

// SearchLedger records the last automatic search of an (item, slot) pair
// and the backlog cycle it belonged to (DLD-116). Cooldowns live here,
// never in tags.
type SearchLedger struct{ ent.Schema }

func (SearchLedger) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("item_id").Immutable(),
		field.String("slot_definition_id").NotEmpty().Immutable(),
		field.Int64("rule_id").Optional().Nillable(),
		field.Int64("cycle_id").NonNegative().Default(0),
		field.Time("last_searched_at"),
		field.String("last_outcome").Default(""),
		// A user acknowledgement of a recurrence exclusion (DLD-093):
		// failures before it no longer count.
		field.Time("recurrence_ack_at").Optional().Nillable(),
	)
}

func (SearchLedger) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item", Item.Type).Field("item_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("rule", BacklogRule.Type).Field("rule_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (SearchLedger) Indexes() []ent.Index {
	return []ent.Index{index.Fields("item_id", "slot_definition_id").Unique()}
}
