package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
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

// TVPackDownload is the provenance of a season pack Download (D30): the
// season search and requester it came from, the placement it was grabbed
// for and the offer snapshot it was authorized under. Its lifecycle is the
// Download's, and its claims are the Download's targets: exactly the
// episodes that gain from it, one per slot (EVL-090). The offer snapshot
// still lists every covered episode, so already-satisfied ones can be shown
// as covered by the pack.
type TVPackDownload struct{ ent.Schema }

func (TVPackDownload) Fields() []ent.Field {
	return []ent.Field{
		field.String("download_id").NotEmpty().Immutable(),
		// The season search and requester of an interactive grab. An
		// automatic grab from the TV grab transaction (EVL-093) has neither.
		field.Int64("search_job_id").Positive().Optional().Nillable().Immutable(),
		field.Time("search_created_at").Optional().Nillable().Immutable(),
		field.String("requester_id").NotEmpty().Optional().Nillable().Immutable(),
		field.Int64("title_slot_id").Immutable(),
		field.Int64("season_id").Immutable(),
		field.String("root_folder_id").NotEmpty().Immutable(),
		field.String("placement_path").NotEmpty().Immutable(),
		// release_id repeats the Download's, for the uniqueness indexes.
		field.String("release_id").NotEmpty().Immutable(),
		field.Bool("full_season").Immutable(),
		field.JSON("offer_snapshot", &model.TVPackOffer{}).Optional().Immutable().Sensitive(),
	}
}

func (TVPackDownload) Edges() []ent.Edge {
	restrict := entsql.OnDelete(entsql.Restrict)
	return []ent.Edge{
		edge.From("download", Download.Type).Ref("tv_pack").Field("download_id").Unique().Required().Immutable(),
		edge.To("title_slot", TitleSlot.Type).Field("title_slot_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("season", Entity.Type).Field("season_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("root_folder", RootFolder.Type).Field("root_folder_id").Unique().Required().Immutable().Annotations(restrict),
	}
}

func (TVPackDownload) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("search_job_id", "search_created_at", "release_id").Unique(),
		index.Fields("title_slot_id", "release_id").Unique(),
	}
}

// TVPackPlacement journals one additive file and all its episode links. The
// journal survives logical restore independently of River and its fences.
type TVPackPlacement struct{ ent.Schema }

func (TVPackPlacement) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Immutable(),
		field.String("download_id").NotEmpty().Immutable(),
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
		edge.To("download", Download.Type).Field("download_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (TVPackPlacement) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("download_id", "ordinal").Unique(),
		index.Fields("download_id", "library_path").Unique(),
	}
}
