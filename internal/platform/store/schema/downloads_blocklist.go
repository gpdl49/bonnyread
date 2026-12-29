package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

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
