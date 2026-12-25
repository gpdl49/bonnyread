package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Movie has one fixture or read-only adopted placement.
type Movie struct{ ent.Schema }

func (Movie) Fields() []ent.Field {
	return []ent.Field{
		field.Enum("kind").Values("movie").Default("movie").Immutable(),
		field.String("metadata_id").NotEmpty().MaxLen(128).Immutable().Unique(),
		field.String("title").NotEmpty().Immutable(),
		field.Int("year").Positive().Immutable(),
		field.Int("runtime_minutes").Positive().Optional().Nillable(),
		field.String("slot").NotEmpty().Immutable(),
		// A rescan follows an adopted file moved to another folder of its
		// root, so the slot path is mutable (IMP-079).
		field.String("slot_path").Optional().NotEmpty(),
		field.Strings("external_ids").Optional().Immutable(),
		// item_id is the Item(kind=movie) this legacy row is projected onto
		// (D20, RDM-005). Null until the projection runs. There is no foreign
		// key: expand-only migrations cannot add one to an existing table.
		field.Int64("item_id").Optional().Nillable(),
	}
}

func (Movie) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("kind").Unique().StorageKey("movie_fixture_kind").Annotations(entsql.IndexWhere("slot_path IS NULL")),
		index.Fields("item_id"),
	}
}
