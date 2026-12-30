package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

func domainTimestamps() []ent.Field {
	return []ent.Field{
		field.Time("created_at").Default(domainNow).Immutable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}

func domainNow() time.Time { return time.Now().UTC() }

// Entity is a catalog grouping or credit node. A TV season is a child of a series.
type Entity struct{ ent.Schema }

func (Entity) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Enum("kind").Values("series", "season", "artist", "author", "comic_volume",
			"network", "person", "movie_collection", "book_series", "label", "publisher").Immutable(),
		field.String("title").NotEmpty(),
		field.String("sort_title").NotEmpty(),
		field.String("clean_title").NotEmpty(),
		field.Enum("status").Values("continuing", "ended", "upcoming", "active", "inactive", "unknown").Default("unknown"),
		field.Int("year").Positive().Optional().Nillable(),
		field.Int("number").NonNegative().Optional().Nillable(),
		field.Int64("parent_id").Optional().Nillable(),
		field.JSON("attrs", map[string]any{}).Optional(),
		field.Enum("catalog_state").Values("stub", "complete", "tombstoned").Default("stub"),
		field.Time("refreshed_at").Optional().Nillable(),
	)
}

func (Entity) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("series_info", SeriesInfo.Type).Unique().StorageKey(edge.Column("id")).
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("children", Entity.Type).Annotations(entsql.OnDelete(entsql.Restrict)).
			From("parent").Unique().Field("parent_id"),
	}
}

func (Entity) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("kind", "clean_title"),
		index.Fields("parent_id", "number"),
		index.Fields("parent_id", "number").Unique().StorageKey("entity_season_number").
			Annotations(entsql.IndexWhere("kind = 'season' AND catalog_state <> 'tombstoned'")),
	}
}

func (Entity) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"entity_season_parent_and_number": "kind <> 'season' OR (parent_id IS NOT NULL AND number IS NOT NULL AND number >= 0)",
		"entity_series_has_no_parent":     "kind <> 'series' OR parent_id IS NULL",
	})}
}

// SeriesInfo holds catalog facts. The effective series type lives on Title.
type SeriesInfo struct{ ent.Schema }

func (SeriesInfo) Fields() []ent.Field {
	incremental := false
	return append(domainTimestamps(),
		field.Int64("id").Immutable().Annotations(entsql.Annotation{Incremental: &incremental}),
		field.String("original_language").Optional(),
		field.Enum("suggested_series_type").Values("standard", "daily", "anime").Default("standard"),
		// suggested_series_type_origin marks a seeded, non-default suggestion
		// (MET-031) or set from the scene-mapping daily list (daily_list,
		// MET-030). It is null for the standard fallback.
		field.Enum("suggested_series_type_origin").Values("daily_heuristic", "daily_list").Optional().Nillable(),
	)
}

func (SeriesInfo) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("entity", Entity.Type).Ref("series_info").Unique().Required().Immutable(),
	}
}
