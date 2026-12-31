package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// GrabSlot is the row every automatic grab transaction for one movie slot
// updates first (EVL-093 step 1): a row lock on PostgreSQL, and the slot
// version recorded on decisions. SQLite transactions begin immediate.
type GrabSlot struct{ ent.Schema }

func (GrabSlot) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("item_id").Positive().Immutable(),
		field.String("slot").NotEmpty().Immutable(),
		field.Int64("version").Positive().Default(1),
	}
}

func (GrabSlot) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item", Item.Type).Field("item_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (GrabSlot) Indexes() []ent.Index {
	return []ent.Index{index.Fields("item_id", "slot").Unique()}
}

// PendingGrab is a persisted hold (EVL-077): a deferred candidate waiting
// for its delay, or an accepted candidate kept as a fallback for the
// selected one. The release snapshot carries the indexer's NZB link with
// the API key removed, as Download.nzb_url does.
type PendingGrab struct{ ent.Schema }

func (PendingGrab) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("item_id").Positive().Immutable(),
		field.String("slot").NotEmpty().Immutable(),
		// release_key is the stored result ID ("managed:<indexer>:<key>").
		field.String("release_key").NotEmpty().Immutable(),
		field.String("indexer_id").NotEmpty().Immutable(),
		field.String("title").NotEmpty(),
		field.JSON("release", model.IndexerRelease{}),
		// source is the evaluation mode the hold was found in (EVL-070).
		field.Enum("source").Values("rss", "automatic"),
		field.Enum("reason").Values("delay", "fallback", "client_unavailable", "grab_budget"),
		field.JSON("reason_params", map[string]any{}).Optional(),
		field.Time("first_seen_at").Immutable(),
		field.Time("window_start"),
		field.Time("due_at"),
		field.Time("expires_at").Optional().Nillable(),
		field.Time("created_at").Default(domainNow).Immutable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
		// A TV hold belongs to one TitleSlot and season (04-evaluation §4
		// PendingGrab title, item_ids). item_id is then the anchor episode:
		// the first Item of the release's payload, so (item_id, slot,
		// release_key) stays unique per TitleSlot and release. item_ids are
		// the ItemSlots of the payload, for invalidation (EVL-079).
		field.Int64("title_slot_id").Optional().Nillable().Immutable(),
		field.Int64("season_id").Optional().Nillable().Immutable(),
		field.JSON("item_slot_ids", []int64{}).Optional(),
	}
}

func (PendingGrab) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item", Item.Type).Field("item_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (PendingGrab) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("item_id", "slot", "release_key").Unique(),
		index.Fields("due_at"),
		index.Fields("title_slot_id", "season_id"),
	}
}

// GrabDecision is one persisted, explainable automatic grab decision about
// a matched release for a movie slot (EVL-099, 04-evaluation §4): why it was
// grabbed, held or skipped. Rows are kept 7 days. The ReleaseDecision
// history of 04-evaluation §4 is owned by the decision-history package; this
// table records only automatic grab outcomes.
type GrabDecision struct{ ent.Schema }

func (GrabDecision) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("item_id").Positive().Immutable(),
		field.String("slot").NotEmpty().Immutable(),
		field.String("release_key").NotEmpty().Immutable(),
		field.String("indexer_id").Immutable(),
		field.String("title").NotEmpty().Immutable(),
		field.String("protocol").NotEmpty().Immutable(),
		field.Enum("source").Values("rss", "automatic", "resolve").Immutable(),
		field.Enum("verdict").Values("grabbed", "held", "fallback", "rejected").Immutable(),
		field.JSON("codes", []string{}).Immutable(),
		field.JSON("findings", []model.EvaluationFinding{}).Immutable(),
		field.String("quality").Default("").Immutable(),
		field.Int("score").Default(0).Immutable(),
		field.JSON("rank_key", model.RankKey{}).Optional().Immutable(),
		field.Int64("profile_id").Optional().Nillable().Immutable(),
		field.Int64("profile_version").Optional().Nillable().Immutable(),
		field.Int64("profile_generation").NonNegative().Default(0).Immutable(),
		field.Int64("slot_version").Immutable(),
		field.Time("until").Optional().Nillable().Immutable(),
		field.String("download_id").Optional().Nillable().Immutable(),
		field.Time("created_at").Default(domainNow).Immutable(),
		// TV decisions name their TitleSlot and the ItemSlots of the
		// release's payload and gain; item_id is the anchor episode, as on
		// PendingGrab.
		field.Int64("title_slot_id").Optional().Nillable().Immutable(),
		field.JSON("item_slot_ids", []int64{}).Optional().Immutable(),
		field.JSON("gain_item_slot_ids", []int64{}).Optional().Immutable(),
	}
}

func (GrabDecision) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item", Item.Type).Field("item_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (GrabDecision) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("item_id", "slot", "created_at"),
		index.Fields("title_slot_id", "created_at"),
		index.Fields("release_key"),
		index.Fields("created_at"),
	}
}
