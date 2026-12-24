package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/store/model"
)

// TV acquisition is keyed by ItemSlot, never by season and episode numbers.
// Movies keep Search and Download, whose movie_id is a different identity.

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

// TVDownload is one selected release for an ItemSlot and its import journal.
// The ID is the marker sent to the download client.
type TVDownload struct{ ent.Schema }

func (TVDownload) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.String("id").NotEmpty().Immutable(),
		field.Int64("item_slot_id").Immutable(),
		// Equal to item_slot_id until the phase is terminal, then null. Its
		// unique index allows one active download per slot. The expand-only
		// migration policy does not admit a partial unique index.
		field.Int64("active_item_slot_id").Optional().Nillable(),

		// Provenance of the selected release. release_id is the stored result
		// ID ("managed:<indexer>:<key>"). indexer_id is not a foreign key, so
		// the record outlives its indexer.
		field.String("release_id").NotEmpty().Immutable(),
		field.String("indexer_id").NotEmpty().Immutable(),
		field.String("release_title").NotEmpty().Immutable(),
		// The advertised size; null when the indexer did not report one.
		field.Int64("release_size_bytes").Positive().Optional().Nillable().Immutable(),
		// The indexer's API key is removed, as for Download.nzb_url.
		field.String("nzb_url").NotEmpty().Immutable(),

		field.Enum("phase").Values("submitting", "submission_unknown", "downloading", "duplicate_held",
			"import_blocked", "importing", "imported", "failed").Default("submitting"),
		field.String("detail").Default("queued"),
		// add_intent is committed before the one add request and never reset.
		field.Bool("add_intent").Default(false),
		field.String("client_id").Optional(),
		field.String("held_client_id").Optional(),

		// The import journal is written once, as a unit. root_folder_id pins
		// the destination even if the TitleSlot later moves to another root.
		field.String("root_folder_id").NotEmpty().Optional().Nillable(),
		field.String("source_path").NotEmpty().Optional().Nillable(),
		field.String("library_path").NotEmpty().Optional().Nillable(),
		field.String("sha256").NotEmpty().Optional().Nillable(),
		field.Int64("size_bytes").NonNegative().Optional().Nillable(),

		field.Int64("version").Positive().Default(1),
	)
}

func (TVDownload) Edges() []ent.Edge {
	return []ent.Edge{
		// History and journals must not disappear with a library row.
		edge.To("item_slot", ItemSlot.Type).Field("item_slot_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("root_folder", RootFolder.Type).Field("root_folder_id").Unique().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (TVDownload) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("item_slot_id", "release_id").Unique(),
		index.Fields("active_item_slot_id").Unique(),
		index.Fields("root_folder_id"),
	}
}

func (TVDownload) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		// A CHECK that evaluates to NULL passes, hence the explicit null test.
		"tv_download_active_slot": "((phase IN ('imported', 'failed') AND active_item_slot_id IS NULL) OR " +
			"(phase NOT IN ('imported', 'failed') AND active_item_slot_id IS NOT NULL AND active_item_slot_id = item_slot_id))",
		"tv_download_add_intent": "add_intent OR phase IN ('submitting', 'failed')",
		"tv_download_journal": "((root_folder_id IS NULL AND source_path IS NULL AND library_path IS NULL AND sha256 IS NULL AND size_bytes IS NULL " +
			"AND phase NOT IN ('importing', 'imported')) OR " +
			"(root_folder_id IS NOT NULL AND source_path IS NOT NULL AND library_path IS NOT NULL AND sha256 IS NOT NULL AND size_bytes IS NOT NULL))",
		// 'managed:' and the separator add nine characters to the indexer ID.
		"tv_download_provenance": "substr(release_id, 1, length(indexer_id) + 9) = 'managed:' || indexer_id || ':' " +
			"AND length(release_id) > length(indexer_id) + 9",
		"tv_download_version_positive": "version >= 1",
	})}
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
