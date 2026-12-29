package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// MappingDataset is one runtime-downloaded mapping dataset (08-metadata
// MET-025 to MET-028). The id is the dataset name. Each dataset is a single
// file in a GitHub repository. With follow set, the update job resolves ref;
// otherwise it fetches pinned_commit. The file is verified against the Git
// blob ID the pinned tree names, its sha256 is recorded, and its records are
// stored in scene_mappings or anime_id_maps. Nothing is embedded in the
// binary.
type MappingDataset struct{ ent.Schema }

func (MappingDataset) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.String("id").NotEmpty().Immutable(),
		field.Enum("format").Values("scene_mappings", "anime_lists_fribb", "anime_list_xml").Immutable(),
		// Empty when no repository is configured: the community scene
		// mapping repository has no default yet.
		field.String("repo_url").Default(""),
		field.String("path").NotEmpty(),
		field.String("ref").NotEmpty(),
		field.Bool("follow").Default(true),
		field.Bool("enabled").Default(true),
		field.Int("refresh_interval_min").Positive().Default(360),
		// The administrator's pin when follow is off.
		field.String("pinned_commit").Default(""),
		// An optional sha256 (hex) the pinned file must have.
		field.String("pinned_sha256").Default(""),
		// The commit, Git blob ID and sha256 of the stored records.
		field.String("commit").Default(""),
		field.String("blob").Default(""),
		field.String("sha256").Default(""),
		field.Int("records").NonNegative().Default(0),
		// The scene dataset's daily list (MET-025, MET-030).
		field.JSON("daily", []int64{}).Optional(),
		// fetched_at is the last time the stored records were confirmed to
		// match upstream (MET-033 staleness); checked_at the last attempt.
		field.Time("fetched_at").Optional().Nillable(),
		field.Time("checked_at").Optional().Nillable(),
		field.String("last_error").Default(""),
		field.Int("version").Positive().Default(1),
	)
}

// SceneMapping is one scene-name mapping (MET-025, MET-032) in the shape of
// Sonarr's SceneMapping. Dataset rows are replaced on every import; user
// rows (origin user, no dataset) are layered above them.
type SceneMapping struct{ ent.Schema }

func (SceneMapping) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("tvdb_id").Positive(),
		field.String("title").NotEmpty(),
		field.String("parse_term").NotEmpty(),
		field.String("search_term").Default(""),
		field.Int("season").NonNegative().Optional().Nillable(),
		field.Int("scene_season").NonNegative().Optional().Nillable(),
		field.String("filter_regex").Default(""),
		field.Enum("search_mode").Values("title", "search_term", "both").Optional().Nillable(),
		field.Enum("origin").Values("dataset", "seed_xem", "seed_tvdb_alias", "seed_heuristic", "user"),
		field.String("dataset_id").Optional().Nillable(),
	)
}

func (SceneMapping) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("dataset", MappingDataset.Type).Field("dataset_id").Unique().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (SceneMapping) Indexes() []ent.Index {
	return []ent.Index{index.Fields("tvdb_id"), index.Fields("parse_term"), index.Fields("dataset_id")}
}

func (SceneMapping) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"scene_mapping_origin": "((origin = 'dataset') = (dataset_id IS NOT NULL))",
	})}
}

// AnimeIDMap maps a TVDB series (and season) or TMDb id to AniDB, MyAnimeList
// and AniList ids (MET-027).
type AnimeIDMap struct{ ent.Schema }

func (AnimeIDMap) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.String("dataset_id").Immutable(),
		field.Int64("tvdb_id").Positive().Optional().Nillable(),
		field.Int("tvdb_season").NonNegative().Optional().Nillable(),
		field.Int("episode_offset").Optional().Nillable(),
		field.Int64("anidb_id").Positive().Optional().Nillable(),
		field.Int64("mal_id").Positive().Optional().Nillable(),
		field.Int64("anilist_id").Positive().Optional().Nillable(),
		field.Int64("tmdb_id").Positive().Optional().Nillable(),
		field.Enum("tmdb_kind").Values("tv", "movie").Optional().Nillable(),
	}
}

func (AnimeIDMap) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("dataset", MappingDataset.Type).Field("dataset_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (AnimeIDMap) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("dataset_id"), index.Fields("tvdb_id"), index.Fields("anidb_id"),
		index.Fields("mal_id"), index.Fields("anilist_id"),
	}
}
