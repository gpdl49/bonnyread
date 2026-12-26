package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/store/model"
)

// TV acquisition is keyed by ItemSlot, never by season and episode numbers.
// TV episode downloads are Downloads with one DownloadTarget each (D20).

// TVSearch is one release search for an ItemSlot. IndexerSearch rows hold its
// results under the same search ID.
type TVSearch struct{ ent.Schema }

func (TVSearch) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Int64("item_slot_id").Immutable(),
		field.Enum("state").Values("queued", "succeeded", "failed").Default("queued"),
		field.Time("created_at").Default(domainNow).Immutable(),
	}
}

func (TVSearch) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item_slot", ItemSlot.Type).Field("item_slot_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (TVSearch) Indexes() []ent.Index {
	return []ent.Index{index.Fields("item_slot_id")}
}

// TVPackGrab holds a reservation and its lifecycle state. The offer snapshot
// retains the footprint after a verified import releases its active claims.
type TVPackGrab struct{ ent.Schema }

func (TVPackGrab) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Time("created_at").Default(domainNow).Immutable(),
		field.Int64("search_job_id").Positive().Immutable(),
		field.Time("search_created_at").Immutable(),
		field.String("requester_id").NotEmpty().Immutable(),
		field.Int64("title_slot_id").Immutable(),
		field.Int64("season_id").Immutable(),
		field.String("root_folder_id").NotEmpty().Immutable(),
		field.String("placement_path").NotEmpty().Immutable(),
		field.String("release_id").NotEmpty().Immutable(),
		field.String("indexer_id").NotEmpty().Immutable(),
		field.String("release_title").NotEmpty().Immutable(),
		field.Int64("release_size_bytes").NonNegative().Immutable(),
		field.String("nzb_url").NotEmpty().Immutable().Sensitive(),
		field.Bool("full_season").Immutable(),
		field.JSON("offer_snapshot", &model.TVPackOffer{}).Optional().Immutable().Sensitive(),
		field.Enum("phase").Values("prepared", "submitting", "submission_unknown", "downloading", "duplicate_held", "payload_blocked", "payload_ready", "imported", "failed").Default("prepared"),
		field.Bool("add_intent").Default(false),
		field.Int64("version").Positive().Default(1),
		field.String("client_id").Default(""),
		field.String("held_client_id").Default(""),
		field.String("detail").Default(""),
	}
}

func (TVPackGrab) Edges() []ent.Edge {
	restrict := entsql.OnDelete(entsql.Restrict)
	return []ent.Edge{
		edge.To("title_slot", TitleSlot.Type).Field("title_slot_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("season", Entity.Type).Field("season_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("root_folder", RootFolder.Type).Field("root_folder_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("targets", TVPackGrabTarget.Type).Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (TVPackGrab) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("search_job_id", "search_created_at", "release_id").Unique(),
		index.Fields("title_slot_id", "release_id").Unique(),
	}
}

// TVPackGrabTarget reserves every covered slot, including payload episodes
// that yield no gain. The unique slot index excludes overlapping packs.
type TVPackGrabTarget struct{ ent.Schema }

func (TVPackGrabTarget) Fields() []ent.Field {
	return []ent.Field{
		field.String("grab_id").NotEmpty().Immutable(),
		field.Int64("item_slot_id").Immutable(),
		field.Int("episode").Positive().Immutable(),
		field.Bool("gain").Immutable(),
	}
}

func (TVPackGrabTarget) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("grab", TVPackGrab.Type).Ref("targets").Field("grab_id").Unique().Required().Immutable(),
		edge.To("item_slot", ItemSlot.Type).Field("item_slot_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (TVPackGrabTarget) Indexes() []ent.Index {
	return []ent.Index{index.Fields("item_slot_id").Unique(), index.Fields("grab_id", "episode").Unique()}
}

// TVPackPlacement journals one additive file and all its episode links. The
// journal survives logical restore independently of River and its fences.
type TVPackPlacement struct{ ent.Schema }

func (TVPackPlacement) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Immutable(),
		field.String("grab_id").NotEmpty().Immutable(),
		field.Int("ordinal").NonNegative().Immutable(),
		field.UUID("root_marker", uuid.UUID{}).Immutable(),
		field.String("source_path").NotEmpty().Immutable(),
		field.String("library_path").NotEmpty().Immutable(),
		field.String("sha256").NotEmpty().Immutable(),
		field.Int64("size_bytes").Positive().Immutable(),
		field.JSON("item_slot_ids", []int64{}).Immutable(),
		field.Int64("file_id").Optional().Nillable(),
		field.Bool("cleaned").Default(false),
	}
}

func (TVPackPlacement) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("grab", TVPackGrab.Type).Field("grab_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (TVPackPlacement) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("grab_id", "ordinal").Unique(),
		index.Fields("grab_id", "library_path").Unique(),
	}
}
