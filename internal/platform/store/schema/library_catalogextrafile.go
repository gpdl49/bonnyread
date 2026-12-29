package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// CatalogExtraFile owns the root-relative path of a sidecar via its
// shared subtitle record. ExtraFile remains the legacy movie extras table.
type CatalogExtraFile struct{ ent.Schema }

func (CatalogExtraFile) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("subtitle_id").Immutable(),
		// A rename moves it with its media file (IMP-073).
		field.String("path").NotEmpty(),
		field.Enum("kind").Values("subtitle").Immutable(),
		field.Bool("managed").Immutable(),
	}
}

func (CatalogExtraFile) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("subtitle", Subtitle.Type).Ref("extra_file").Field("subtitle_id").Unique().Required().Immutable(),
	}
}

func (CatalogExtraFile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("path")}
}
