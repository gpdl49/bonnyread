package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Subtitle is owned by the shared catalog file. A sidecar path belongs to
// its catalog extra file.
type Subtitle struct{ ent.Schema }

func (Subtitle) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("media_file_id").Immutable(),
		field.Enum("origin").Values("embedded", "external", "downloaded", "uploaded", "manual", "extracted", "translated", "generated").Immutable(),
		field.String("language"),
		field.Bool("hi").Default(false),
		field.Bool("forced").Default(false),
		field.Bool("is_default").Default(false),
		field.String("format"),
		field.Int("stream_index").Optional().Nillable().Immutable(),
		field.String("provider").Optional(),
		field.String("provider_sub_id").Optional(),
		field.String("release_info").Optional(),
		field.String("uploader").Optional(),
		field.Int("score").Optional().Nillable(),
		field.Int("score_max").Optional().Nillable(),
		field.JSON("matches", []string{}).Optional(),
		field.JSON("sync", map[string]any{}).Optional(),
		field.JSON("mods", []string{}).Optional(),
	}
}

func (Subtitle) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("media_file", CatalogFile.Type).Field("media_file_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("extra_file", CatalogExtraFile.Type).Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (Subtitle) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("media_file_id", "stream_index").Unique(),
		index.Fields("media_file_id", "language", "forced"),
	}
}

func (Subtitle) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"subtitle_stream_index": "((origin = 'embedded' AND stream_index IS NOT NULL AND stream_index >= 0) OR (origin <> 'embedded' AND stream_index IS NULL))",
	})}
}
