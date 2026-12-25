package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Track is a component of an album release (DOM-020).
type Track struct{ ent.Schema }

func (Track) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("edition_id"),
		field.Int("medium").NonNegative(),
		field.Int("position").NonNegative(),
		// The printed number, such as "A1".
		field.String("number_text").Default(""),
		field.String("title").NotEmpty(),
		field.Int("duration_ms").NonNegative().Default(0),
		// Set when the track credit differs from the album artist.
		field.Int64("artist_id").Optional().Nillable(),
	)
}

func (Track) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("edition", Edition.Type).Field("edition_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("artist", Entity.Type).Field("artist_id").Unique().
			Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (Track) Indexes() []ent.Index {
	return []ent.Index{index.Fields("edition_id", "medium", "position").Unique()}
}
