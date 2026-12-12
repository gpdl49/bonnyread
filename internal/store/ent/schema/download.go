package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type Download struct{ ent.Schema }

func (Download) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Int("movie_id").Positive().Immutable(),
		field.String("release_title").NotEmpty().Immutable(),
		field.String("release_id").NotEmpty().Immutable(),
		field.String("nzb_url").NotEmpty().Immutable(),
		field.Enum("phase").Values("submitting", "submission_unknown", "downloading", "duplicate_held", "import_blocked", "importing", "imported", "failed").Default("submitting"),
		field.String("detail").Default("queued"),
		field.Bool("add_intent").Default(false),
		field.String("client_id").Optional(),
		field.String("held_client_id").Optional(),
		field.String("library_path").Optional(),
		field.String("source_path").Optional(),
		field.String("sha256").Optional(),
		field.Int64("size_bytes").NonNegative().Optional(),
		field.Int64("version").Positive().Default(1),
	}
}

func (Download) Indexes() []ent.Index {
	return []ent.Index{index.Fields("movie_id", "release_id").Unique()}
}
