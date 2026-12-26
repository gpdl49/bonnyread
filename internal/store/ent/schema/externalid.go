package schema

import (
	"fmt"
	"slices"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// ExternalID is the shared provider identifier map. Provider names are stored as strings.
type ExternalID struct{ ent.Schema }

func (ExternalID) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("provider").Validate(func(value string) error {
			providers := []string{"tvdb", "tmdb", "imdb", "tvmaze", "mal", "anilist", "anidb",
				"musicbrainz", "hardcover", "openlibrary", "isbn", "asin", "goodreads", "stashdb", "tpdb", "comicvine", "metron",
				// fixture is the first-live metadata fixture service (fixture:lantern-harbor).
				"fixture"}
			if !slices.Contains(providers, value) {
				return fmt.Errorf("unknown external ID provider %q", value)
			}
			return nil
		}).Immutable(),
		field.String("namespace").NotEmpty().Immutable(),
		field.String("value").NotEmpty().Immutable(),
		field.Enum("state").Values("active", "merged", "deleted").Default("active"),
		field.String("merged_into_value").Optional().NotEmpty().Nillable(),
		field.Time("confirmed_at").Optional().Nillable(),
		field.Int64("entity_id").Optional().Nillable(),
		field.Int64("item_id").Optional().Nillable(),
	)
}

func (ExternalID) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("entity", Entity.Type).Field("entity_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("item", Item.Type).Field("item_id").Unique().Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (ExternalID) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("provider", "namespace", "value").Unique(),
		index.Fields("entity_id", "provider", "namespace").Unique().
			Annotations(entsql.IndexWhere("state = 'active' AND entity_id IS NOT NULL")),
		index.Fields("item_id", "provider", "namespace").Unique().
			Annotations(entsql.IndexWhere("state = 'active' AND item_id IS NOT NULL")),
		index.Fields("entity_id"),
		index.Fields("item_id"),
	}
}

const exactlyOneCatalogOwner = "((entity_id IS NOT NULL) <> (item_id IS NOT NULL))"

func (ExternalID) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"external_id_owner": exactlyOneCatalogOwner,
		"external_id_merge_target": "((state = 'merged' AND merged_into_value IS NOT NULL) OR " +
			"(state <> 'merged' AND merged_into_value IS NULL))",
	})}
}
