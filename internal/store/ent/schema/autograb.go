package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

// Automatic grabbing, delay profiles and pending holds (04-evaluation
// §3.12–3.17, 07-profiles PRF-073). First-live movies name their slot by
// string, as SlotProfile does; these rows move to ItemSlot and
// SlotDefinition when movies adopt the library model.

// DelayProfile is the PCD delay profile shape with the extension-schema
// bypasses (EVL-073, 07-profiles §4 DelayProfile). Tags are stored, but
// titles have none yet, so tag-scoped resolution (PRF-073) does not happen.
type DelayProfile struct{ ent.Schema }

func (DelayProfile) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("name").NotEmpty().Unique(),
		field.Enum("preferred_protocol").Values("usenet", "torrent").Default("usenet"),
		field.Int64("usenet_delay_seconds").NonNegative().Default(0),
		field.Int64("torrent_delay_seconds").NonNegative().Default(0),
		field.Bool("bypass_if_highest_quality").Default(false),
		field.Bool("bypass_if_above_score").Default(false),
		field.Int("bypass_min_score").Default(0),
		field.Int64("version").Positive().Default(1),
		// Origin and PcdEntityID mark a row the PCD materialiser owns
		// (07-profiles §3.16).
		field.Enum("origin").Values("local", "upstream", "detached").Default("local"),
		field.Int64("pcd_entity_id").Optional().Nillable(),
		// OnlyProtocol rejects releases of the other protocol (PCD
		// only_usenet and only_torrent).
		field.Bool("only_protocol").Default(false),
		// No evaluation reads it: there is no DDL protocol yet (D11).
		field.Int64("ddl_delay_seconds").NonNegative().Default(0),
		field.JSON("tags", []string{}).Optional(),
		// Slots limits the profile to these slot discriminators when a
		// quality profile's delay applies; empty means every slot.
		field.JSON("slots", []string{}).Optional(),
	)
}

func (DelayProfile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("pcd_entity_id")}
}

// DelaySlot is a slot's delay profile override (PRF-073: the
// SlotDefinition override). A slot without a row has no delay.
type DelaySlot struct{ ent.Schema }

func (DelaySlot) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Enum("media_kind").Values("movie", "tv", "music", "book", "adult", "comic").Immutable(),
		field.String("slot").NotEmpty().Immutable(),
		field.Int64("delay_profile_id"),
	)
}

func (DelaySlot) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("delay_profile", DelayProfile.Type).Field("delay_profile_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (DelaySlot) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("media_kind", "slot").Unique(),
		index.Fields("delay_profile_id"),
	}
}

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
		field.JSON("release", acquisition.Release{}),
		// source is the evaluation mode the hold was found in (EVL-070).
		field.Enum("source").Values("rss", "automatic"),
		field.Enum("reason").Values("delay", "fallback"),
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

// MediaSettings holds the per-kind media settings that evaluation reads
// (07-profiles MediaSettingsPreset). A kind without a row uses the
// defaults. propers_repacks is the propers policy of EVL-068.
type MediaSettings struct{ ent.Schema }

func (MediaSettings) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Enum("media_kind").Values("movie", "tv").Immutable(),
		field.Enum("propers_repacks").Values("prefer_and_upgrade", "do_not_upgrade", "do_not_prefer").Default("prefer_and_upgrade"),
		field.Int64("version").Positive().Default(1),
	)
}

func (MediaSettings) Indexes() []ent.Index {
	return []ent.Index{index.Fields("media_kind").Unique()}
}
