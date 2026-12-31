package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type Download struct{ ent.Schema }

func (Download) Fields() []ent.Field {
	return append(append(downloadTimestamps(),
		field.String("id").NotEmpty().Immutable(),
		field.String("release_title").NotEmpty().Immutable(),
		field.String("release_id").NotEmpty().Immutable(),
		field.String("nzb_url").NotEmpty().Immutable(),
		// The indexer of a managed release ("managed:<indexer>:<key>"). Not a
		// foreign key, so the record outlives its indexer.
		field.String("indexer_id").NotEmpty().Optional().Nillable().Immutable(),
		// The advertised size; null when the indexer did not report one.
		field.Int64("release_size_bytes").Positive().Optional().Nillable().Immutable(),
		field.JSON("release_metadata", &model.ReleaseMetadata{}).Optional().Immutable().Sensitive(),
		// root_folder_id pins an import journal's destination even if the
		// TitleSlot later moves to another root. Movie journals leave it null.
		// Not a foreign key: SQLite cannot add one without a table rebuild.
		field.String("root_folder_id").NotEmpty().Optional().Nillable(),
		// Phase values and allowed transitions: DLD-040, DLD-042
		// (store.DownloadPhaseAllowed). imported, failed and abandoned are
		// terminal; extracting and processing are written by the extraction
		// and processing-hold packages.
		field.Enum("phase").Values("submitting", "submission_unknown", "downloading", "duplicate_held", "extracting", "processing",
			"import_blocked", "importing", "imported", "failed", "abandoned").Default("submitting"),
		field.Time("phase_entered_at").Optional().Nillable(),
		field.String("detail").Default("queued"),
		field.Bool("add_intent").Default(false),
		field.String("client_id").Optional(),
		field.String("held_client_id").Optional(),
		field.String("library_path").Optional(),
		field.String("source_path").Optional(),
		field.String("sha256").Optional(),
		field.Int64("size_bytes").NonNegative().Optional(),
		field.Int64("version").Positive().Default(1),
		// Torrent lifecycle (05-downloads §6, §8, §13, §14). Retention is the
		// payload's state in the client, orthogonal to phase (DLD-045).
		field.Enum("retention").Values("none", "active", "seeding", "stopped", "removed", "vanished").Default("none"),
		// torrent_target identifies the torrent client that owns the payload.
		field.String("torrent_target").Optional(),
		// Old rows have no verified NZBFast endpoint and keep a NULL target.
		field.String("usenet_target").Optional(),
		field.JSON("seed_obligation", &model.SeedObligation{}).Optional(),
		// private is unknown (null) until the indexer or client reports it;
		// once true it never reverts (DLD-012).
		field.Bool("private").Optional().Nillable(),
		field.JSON("torrent_observation", &model.TorrentObservation{}).Optional(),
		field.Time("observed_at").Optional().Nillable(),
		field.Int64("no_progress_seconds").NonNegative().Default(0),
		field.Int64("progress_mark_bytes").NonNegative().Default(0),
		// removal is the pending client disposition decided by the seeding
		// manager or the failure handler.
		field.Enum("removal").Values("remove", "remove_data").Optional().Nillable(),
		field.Time("cleanup_pending_since").Optional().Nillable(),
		field.Bool("data_deleted").Default(false),
		// retention_detail is a typed code for the last retention change, for
		// example a removal demoted because a library hardlink shares the data.
		field.String("retention_detail").Optional(),
		field.Time("failed_at").Optional().Nillable(),
		// absent_polls counts consecutive complete client snapshots that
		// lacked the item since absent_since, the first miss (DLD-039).
		field.Int64("absent_polls").NonNegative().Default(0),
		field.Time("absent_since").Optional().Nillable(),
		// The reannounce loop of a new private torrent its tracker reports
		// unregistered (DLD-102): attempts made and the last attempt.
		field.Int64("reannounce_attempts").NonNegative().Default(0),
		field.Time("reannounced_at").Optional().Nillable(),
		// unlinked_at is when the seeding manager first found no library file
		// linked to the payload under its rule's unlinked_mode (DLD-096).
		field.Time("unlinked_at").Optional().Nillable(),
	), append(downloadPolicyFields(), downloadStagingFields()...)...)
}

// downloadTimestamps are null on movie downloads recorded before the columns
// existed. A SQLite table rebuild would cascade into the targets, because
// migrations run in one transaction with foreign keys enforced.
func downloadTimestamps() []ent.Field {
	return []ent.Field{
		field.Time("created_at").Default(domainNow).Optional().Nillable().Immutable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow).Optional().Nillable(),
	}
}

func (Download) Edges() []ent.Edge {
	return append([]ent.Edge{
		// The targets are the Download's (Item, slot) pairs (D20, DLD-047).
		edge.To("targets", DownloadTarget.Type).Annotations(entsql.OnDelete(entsql.Cascade)),
		// A season pack's provenance (D30).
		edge.To("tv_pack", TVPackDownload.Type).Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
	}, downloadPolicyEdges()...)
}

func (Download) Indexes() []ent.Index {
	// A Download's items are its targets' items (DLD-047); the grab checks
	// release reuse through the targets (EVL-091).
	return []ent.Index{
		index.Fields("release_id"),
		index.Fields("retention"),
		index.Fields("root_folder_id"),
		index.Fields("phase").StorageKey("download_phase"),
	}
}
