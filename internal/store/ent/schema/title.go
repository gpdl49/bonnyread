package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Title is a library entry for a catalog node and holds user settings.
type Title struct{ ent.Schema }

func (Title) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Enum("kind").Values("series", "movie", "artist", "author", "comic_volume", "scene", "adult_movie").Immutable(),
		field.Enum("media_kind").Values("tv", "movie", "music", "book", "adult", "comic").Immutable(),
		field.Enum("series_type").Values("standard", "daily", "anime").Optional().Nillable(),
		field.Bool("use_scene_numbering").Optional().Nillable(),
		field.Bool("include_specials").Default(false),
		field.Int64("entity_id").Optional().Nillable(),
		field.Int64("item_id").Optional().Nillable(),
	)
}

func (Title) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("item", Item.Type).Field("item_id").Unique().Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (Title) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("entity_id").Unique().Annotations(entsql.IndexWhere("entity_id IS NOT NULL")),
		index.Fields("item_id").Unique().Annotations(entsql.IndexWhere("item_id IS NOT NULL")),
	}
}

func (Title) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"title_owner": exactlyOneCatalogOwner,
		"title_tv_kind": "((kind = 'series' AND media_kind = 'tv' AND entity_id IS NOT NULL AND series_type IS NOT NULL) OR " +
			"(kind <> 'series' AND media_kind <> 'tv' AND series_type IS NULL AND use_scene_numbering IS NULL AND NOT include_specials))",
	})}
}
