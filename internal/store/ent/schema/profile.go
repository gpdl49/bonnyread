package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/store/model"
)

// The profile tables hold local profiles and custom formats in the
// effective-state shape of 07-profiles §4. The PCD materialiser writes the
// effective state of linked databases into the same rows (origin upstream
// or detached, pcd_entity_id set, name qualified as <short name>/<name>);
// rows with a pcd_entity_id belong to the materialiser and the local CRUD
// API does not write them. Regex patterns are inlined into conditions.

// QualityProfile is a quality profile (07-profiles §4 QualityProfile).
type QualityProfile struct{ ent.Schema }

func (QualityProfile) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		// Names are unique per media kind: a PCD profile materialises one
		// row per kind it applies to, under the same qualified name.
		field.String("name").NotEmpty(),
		field.String("description").Default(""),
		field.Enum("media_kind").Values("movie", "tv", "music", "book", "adult", "comic").Default("movie").Immutable(),
		field.Enum("family").Values("video", "audio", "text", "archive").Default("video"),
		field.Enum("origin").Values("local", "upstream", "detached").Default("local"),
		// PcdEntityID links a materialised row to its PCD entity; unique
		// per media kind, enforced by the materialiser.
		field.Int64("pcd_entity_id").Optional().Nillable(),
		// Items are read and written whole, worst first.
		field.JSON("items", []model.QualityProfileItem{}),
		field.String("cutoff").NotEmpty(),
		field.Bool("upgrades_allowed").Default(false),
		field.Int("min_cf_score").Default(0),
		field.Int("upgrade_until_score").Default(0),
		field.Int("upgrade_score_increment").Positive().Default(1),
		field.String("language").Default(""),
		field.Int64("version").Positive().Default(1),
		// The delay in effect when no slot overrides it (PRF-073). Columns
		// added to existing tables carry no foreign key, so the migration
		// stays expand-only; the materialiser keeps the reference valid.
		field.Int64("delay_profile_id").Optional().Nillable(),
	)
}

func (QualityProfile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("pcd_entity_id"), index.Fields("media_kind", "name").Unique()}
}

// CustomFormat is a named condition set (07-profiles §4 CustomFormat).
type CustomFormat struct{ ent.Schema }

func (CustomFormat) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("name").NotEmpty().Unique(),
		field.String("description").Default(""),
		field.Bool("include_in_rename").Default(false),
		field.Enum("origin").Values("local", "upstream", "detached").Default("local"),
		field.Int64("pcd_entity_id").Optional().Nillable(),
		field.Int64("version").Positive().Default(1),
	)
}

func (CustomFormat) Indexes() []ent.Index {
	return []ent.Index{index.Fields("pcd_entity_id")}
}

// CustomFormatCondition is one condition with its typed payload
// (07-profiles §4 CfCondition). Patterns are stored inline until the Regex
// aggregate exists.
type CustomFormatCondition struct{ ent.Schema }

func (CustomFormatCondition) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("custom_format_id"),
		field.Int("position").NonNegative(),
		field.String("name").NotEmpty(),
		field.String("type").NotEmpty(),
		field.String("domain").Default("*"),
		field.Bool("negate").Default(false),
		field.Bool("required").Default(false),
		field.JSON("payload", model.ConditionPayload{}),
	}
}

func (CustomFormatCondition) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("custom_format", CustomFormat.Type).Field("custom_format_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (CustomFormatCondition) Indexes() []ent.Index {
	return []ent.Index{index.Fields("custom_format_id", "name").Unique()}
}

// ProfileScore is a profile's score for one custom format in one score
// domain; "*" applies to every domain (PRF-080 to PRF-082).
type ProfileScore struct{ ent.Schema }

func (ProfileScore) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("quality_profile_id"),
		field.Int64("custom_format_id"),
		field.String("domain").Default("*"),
		field.Int("score"),
	}
}

func (ProfileScore) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("quality_profile", QualityProfile.Type).Field("quality_profile_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("custom_format", CustomFormat.Type).Field("custom_format_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (ProfileScore) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("quality_profile_id", "custom_format_id", "domain").Unique(),
		index.Fields("custom_format_id"),
	}
}

// SlotProfile links a movie slot to its quality profile (PRF-084). First-live
// movies name their slot by string; the link moves to SlotDefinition and
// TitleSlot when movies adopt the library model.
type SlotProfile struct{ ent.Schema }

func (SlotProfile) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Enum("media_kind").Values("movie", "tv", "music", "book", "adult", "comic").Immutable(),
		field.String("slot").NotEmpty().Immutable(),
		field.Int64("quality_profile_id"),
	)
}

func (SlotProfile) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("quality_profile", QualityProfile.Type).Field("quality_profile_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (SlotProfile) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("media_kind", "slot").Unique(),
		index.Fields("quality_profile_id"),
	}
}

// Blocklist is a blocklisted release identity (DLD-090, EVL-058): the info
// hash for torrents, the indexer and its release key for Usenet, with
// (title, size) as the fallback for both. Matching is global; item_id and
// targets record the scope, for display only.
type Blocklist struct{ ent.Schema }

func (Blocklist) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Enum("protocol").Values("usenet", "torrent").Immutable(),
		field.String("indexer_id").Default("").Immutable(),
		field.String("release_key").NotEmpty().Immutable(),
		field.String("title").NotEmpty().Immutable(),
		field.Int64("size_bytes").Positive().Optional().Nillable().Immutable(),
		field.String("reason").NotEmpty().Immutable(),
		field.Int64("item_id").Optional().Nillable().Immutable(),
		field.String("download_id").Optional().Nillable().Immutable(),
		// Lower-case hex v1 info hash of a torrent release; "" when unknown.
		field.String("info_hash").Default("").Immutable(),
		// The originating Download's (item, slot) targets, for display.
		field.JSON("targets", []model.BlocklistTarget{}).Optional().Immutable(),
		field.Time("created_at").Default(domainNow).Immutable(),
		// Null is permanent (DLD-091).
		field.Time("expires_at").Optional().Nillable(),
	}
}

func (Blocklist) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("indexer_id", "release_key"),
		index.Fields("title"),
		index.Fields("download_id").Unique().Annotations(entsql.IndexWhere("download_id IS NOT NULL")),
		index.Fields("info_hash"),
		index.Fields("reason"),
	}
}

// BlocklistExpiry is a user's expiry rule for one blocklist reason
// (DLD-091). New entries with the reason take it, and saving it re-dates
// the existing entries. A null expire_after_seconds is permanent.
type BlocklistExpiry struct{ ent.Schema }

func (BlocklistExpiry) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable().StorageKey("reason"),
		field.Int64("expire_after_seconds").Positive().Optional().Nillable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}
