package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// SlotDefinition identifies a version slot, with its quality axes and defaults.
type SlotDefinition struct{ ent.Schema }

func (SlotDefinition) Fields() []ent.Field {
	return append(domainTimestamps(),
		// Match the existing RootFolder.slot_definition_id storage type.
		field.String("id").NotEmpty().Immutable(),
		field.Enum("media_kind").Values("tv", "movie", "music", "book", "comic").Immutable(),
		field.String("name").NotEmpty(),
		field.Int("position").NonNegative().Default(0),
		field.Enum("quality_family").Values("video", "audio", "text", "archive"),
		field.String("score_domain").NotEmpty(),
		field.String("discriminator").NotEmpty(),
		field.Bool("default_for_requests").Default(false),
		field.Bool("prefer_indexer_flags").Default(false),
		field.Bool("season_folder").Optional().Nillable(),
		field.Strings("requestable_by").Optional(),
		field.Strings("auto_approve_for").Optional(),
	)
}

func (SlotDefinition) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("media_kind", "name").Unique(),
		index.Fields("media_kind").Unique().Annotations(entsql.IndexWhere("default_for_requests")),
	}
}

// TitleSlot is the library configuration for one Title and SlotDefinition.
type TitleSlot struct{ ent.Schema }

func (TitleSlot) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.Int64("title_id"),
		field.String("slot_definition_id").NotEmpty(),
		field.String("root_folder_id").NotEmpty(),
		field.String("path").NotEmpty(),
		// The profile tables will own these references once introduced.
		field.Int64("quality_profile_id").Positive(),
		field.Int64("delay_profile_override_id").Positive().Optional().Nillable(),
		field.String("naming_scheme_id").Optional().NotEmpty().Nillable(),
		field.Bool("monitored").Default(true),
		field.Bool("season_folder").Optional().Nillable(),
		field.Enum("minimum_availability").Values("announced", "in_cinemas", "released").Optional().Nillable(),
		field.JSON("pack_policy_override", map[string]any{}).Optional(),
	)
}

func (TitleSlot) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("title", Title.Type).Field("title_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("root_folder", RootFolder.Type).Field("root_folder_id").Unique().Required().
			Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("naming_scheme", NamingScheme.Type).Field("naming_scheme_id").Unique().
			Annotations(entsql.OnDelete(entsql.Restrict)),
	}
}

func (TitleSlot) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("title_id", "slot_definition_id").Unique(),
		index.Fields("slot_definition_id"),
		index.Fields("root_folder_id"),
	}
}
