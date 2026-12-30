package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// AltTitle attaches variants and search or parse aliases to a catalog node.
type AltTitle struct{ ent.Schema }

func (AltTitle) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("title").NotEmpty(),
		field.String("clean_title").NotEmpty(),
		field.String("language").Optional().NotEmpty().Nillable(),
		field.Enum("source").Values("metadata", "scene_mapping", "xem", "user", "merged"),
		field.Enum("usage").Values("display", "search", "parse", "all"),
		field.Int("season_scope").NonNegative().Optional().Nillable(),
		field.Int64("entity_id").Optional().Nillable(),
		field.Int64("item_id").Optional().Nillable(),
		// The scene mapping this row is projected from (MET-030); null for
		// rows written directly. Projected rows are replaced, never edited.
		// It is not a foreign key (expand-only migrations cannot add one to
		// an existing table); the projection deletes rows whose mapping is
		// gone.
		field.Int64("scene_mapping_id").Optional().Nillable(),
	)
}

func (AltTitle) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("item", Item.Type).Field("item_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (AltTitle) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("clean_title"),
		index.Fields("entity_id", "season_scope"),
		index.Fields("item_id"),
		index.Fields("scene_mapping_id"),
	}
}

func (AltTitle) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"alt_title_owner":        exactlyOneCatalogOwner,
		"alt_title_season_scope": "season_scope IS NULL OR season_scope >= 0",
	})}
}
