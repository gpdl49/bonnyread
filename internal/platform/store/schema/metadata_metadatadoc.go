package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// metadataSources are the sources whose normalised documents may be cached
// (08-metadata.md data model).
var metadataSources = []string{"tvdb", "tmdb", "thexem", "musicbrainz", "caa", "hardcover", "openlibrary",
	"audnexus", "comicvine", "metron"}

// MetadataDoc is the persistent cache of normalised per-source documents
// (MET-063). hard_expires_at is fetched_at plus the source's terms limit, or
// null when the source has none; TMDb documents expire after 180 days
// (MET-064, MET-065). purged_at records a TMDb terms purge (MET-066).
type MetadataDoc struct{ ent.Schema }

func (MetadataDoc) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Enum("source").Values(metadataSources...).Immutable(),
		field.Enum("kind").Values("series", "episode", "movie", "collection", "person", "artist",
			"release_group", "release", "recording", "work", "edition", "author", "volume", "issue").Immutable(),
		field.String("source_id").NotEmpty().MaxLen(128).Immutable(),
		// Normalised, never a raw HTTP body (MET-063).
		field.JSON("doc", json.RawMessage{}),
		field.Bytes("doc_hash").Optional(),
		field.Time("fetched_at"),
		field.Time("hard_expires_at").Optional().Nillable(),
		field.String("etag").Optional().Nillable(),
		field.String("last_modified").Optional().Nillable(),
		field.Enum("status").Values("ok", "not_found", "redirected").Default("ok"),
		field.String("redirect_source").Optional().Nillable(),
		field.String("redirect_kind").Optional().Nillable(),
		field.String("redirect_id").Optional().Nillable(),
		field.Time("purged_at").Optional().Nillable(),
		// Retained until the cover cache acknowledges eviction, including
		// when a full metadata refresh restores the document meanwhile.
		field.JSON("pending_image_evictions", []string{}).Optional(),
	)
}

func (MetadataDoc) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("source", "kind", "source_id").Unique(),
		index.Fields("source", "hard_expires_at"),
	}
}

// MetadataRefresh is one refresh root (MET-072). terms_deadline is the
// earliest hard expiry of the documents the root depends on (MET-065).
type MetadataRefresh struct{ ent.Schema }

func (MetadataRefresh) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("root_source").NotEmpty().Immutable(),
		field.String("root_kind").NotEmpty().Immutable(),
		field.String("root_id").NotEmpty().MaxLen(128).Immutable(),
		field.String("merge_target").Optional().Nillable(),
		field.Int64("entity_id").Optional().Nillable(),
		field.Int64("item_id").Optional().Nillable(),
		field.Enum("policy").Values("tv_continuing", "tv_ended", "movie", "music_artist", "music_release_group",
			"book_author", "comic_volume"),
		field.Enum("priority").Values("interactive", "change", "due", "background").Default("due"),
		field.Time("next_due_at").Optional().Nillable(),
		field.Time("terms_deadline").Optional().Nillable(),
		field.Time("last_success_at").Optional().Nillable(),
		field.Time("last_attempt_at").Optional().Nillable(),
		field.Int("failures").NonNegative().Default(0),
		// enqueued_at is set while a refresh job for the root is queued or
		// running, so the planner can count it against the source's
		// budget (MET-074).
		field.Time("enqueued_at").Optional().Nillable(),
	)
}

func (MetadataRefresh) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("item", Item.Type).Field("item_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (MetadataRefresh) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("root_source", "root_kind", "root_id").Unique(),
		index.Fields("next_due_at", "priority"),
		index.Fields("terms_deadline"),
		index.Fields("entity_id"),
		index.Fields("item_id"),
	}
}

func (MetadataRefresh) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"metadata_refresh_owner": exactlyOneCatalogOwner,
	})}
}

// MetadataSourceState is the metadata-specific state of one source, or of one
// credential where a source limits per key (08-metadata.md data model).
// credential_id 0 is the source-wide row. Buckets and cooldowns live in the
// shared rate limiter.
type MetadataSourceState struct{ ent.Schema }

func (MetadataSourceState) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("source").NotEmpty().MaxLen(64).Immutable(),
		field.Int64("credential_id").NonNegative().Default(0).Immutable(),
		// change_cursor is the start of the last successful change-feed
		// poll (MET-070).
		field.Time("change_cursor").Optional().Nillable(),
		field.Time("last_polled_at").Optional().Nillable(),
		field.Enum("health").Values("ok", "degraded", "disabled").Default("ok"),
		field.String("degraded_reason").Optional().Nillable(),
	)
}

func (MetadataSourceState) Indexes() []ent.Index {
	return []ent.Index{index.Fields("source", "credential_id").Unique()}
}
