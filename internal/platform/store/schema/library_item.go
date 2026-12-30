package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Item is the generic unit of want. An episode is contained by its season.
type Item struct{ ent.Schema }

func (Item) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Enum("kind").Values("episode", "movie", "album", "book", "issue").Immutable(),
		field.String("title").NotEmpty(),
		field.String("clean_title").NotEmpty(),
		field.Time("release_at").Optional().Nillable(),
		field.Enum("release_precision").Values("instant", "day", "month", "year", "unknown").Default("unknown"),
		field.Int("runtime_min").NonNegative().Optional().Nillable(),
		// Provider-owned movie display fields. User metadata lives outside this projection.
		field.JSON("tmdb_metadata", json.RawMessage{}).Optional(),
		field.Float("sort_key"),
		field.Enum("catalog_state").Values("stub", "complete", "tombstoned").Default("stub"),
		field.Int64("container_id").Optional().Nillable(),
	)
}

func (Item) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("episode_info", EpisodeInfo.Type).Unique().StorageKey(edge.Column("id")).
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("container", Entity.Type).Field("container_id").Unique().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (Item) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("container_id", "sort_key"),
		index.Fields("kind", "release_at"),
		index.Fields("kind", "clean_title"),
	}
}

func (Item) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"item_container_by_kind": "((kind = 'movie' AND container_id IS NULL) OR (kind <> 'movie' AND container_id IS NOT NULL))",
	})}
}

// EpisodeInfo stores default-order numbering and scene mappings separately.
type EpisodeInfo struct{ ent.Schema }

func (EpisodeInfo) Fields() []ent.Field {
	incremental := false
	return append(domainTimestamps(),
		field.Int64("id").Immutable().Annotations(entsql.Annotation{Incremental: &incremental}),
		// Mirrors Item.container_id so the database can enforce unique numbers
		// within each season without making the numbers the episode's identity.
		field.Int64("season_id"),
		field.Int("season_number").NonNegative(),
		field.Int("episode_number").NonNegative(),
		// A retained upstream deletion keeps its number for display without occupying it.
		field.Bool("provider_deleted").Default(false),
		field.Int("absolute_number").NonNegative().Optional().Nillable(),
		field.Int("scene_season").NonNegative().Optional().Nillable(),
		field.Int("scene_episode").NonNegative().Optional().Nillable(),
		field.Int("scene_absolute").NonNegative().Optional().Nillable(),
		field.Bool("unverified_scene").Default(false),
		field.Int("aired_before_season").NonNegative().Optional().Nillable(),
		field.Int("aired_before_episode").NonNegative().Optional().Nillable(),
		field.Int("aired_after_season").NonNegative().Optional().Nillable(),
		// A local calendar date represented as YYYY-MM-DD, independent of Item.release_at.
		field.String("air_date").Optional().Nillable().Validate(func(value string) error {
			_, err := time.Parse(time.DateOnly, value)
			return err
		}),
		field.Enum("finale").Values("series", "season", "midseason").Optional().Nillable(),
	)
}

func (EpisodeInfo) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("item", Item.Type).Ref("episode_info").Unique().Required().Immutable(),
		edge.To("season", Entity.Type).Field("season_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (EpisodeInfo) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("season_id", "episode_number").Unique().Annotations(entsql.IndexWhere("NOT provider_deleted")),
		index.Fields("season_number", "episode_number"),
		index.Fields("absolute_number"),
		index.Fields("scene_season", "scene_episode"),
		index.Fields("air_date"),
	}
}

func (EpisodeInfo) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"episode_default_numbers": "season_number >= 0 AND episode_number >= 0",
		"episode_specials_placement": "season_number = 0 OR " +
			"(aired_before_season IS NULL AND aired_before_episode IS NULL AND aired_after_season IS NULL)",
	})}
}
