package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Edition is a variant of an item: a release of an album or an edition of a
// book (DOM-020, DOM-021). Movie edition names are a file attribute, not an
// Edition (DOM-019).
type Edition struct{ ent.Schema }

func (Edition) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("item_id"),
		field.Enum("kind").Values("album_release", "book_edition").Immutable(),
		field.String("title").NotEmpty(),
		field.String("format").Default(""),
		field.String("language").Optional(),
		field.Time("release_at").Optional().Nillable(),
		// Albums only.
		field.JSON("media", []model.Medium{}).Optional(),
		// Books only: an audio edition rather than text.
		field.Bool("is_audio").Default(false),
		// Albums only.
		field.Enum("status").Values("official", "promotion", "bootleg", "pseudo").Optional().Nillable(),
		field.Int("track_count").NonNegative().Default(0),
	)
}

func (Edition) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("item", Item.Type).Field("item_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (Edition) Indexes() []ent.Index {
	return []ent.Index{index.Fields("item_id")}
}
