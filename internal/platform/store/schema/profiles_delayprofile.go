package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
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
		field.Enum("media_kind").Values("movie", "tv", "music", "book", "comic").Immutable(),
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
