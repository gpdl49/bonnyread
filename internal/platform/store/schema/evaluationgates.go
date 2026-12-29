package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// QualitySize stores local overrides of the built-in video allowances.
type QualitySize struct{ ent.Schema }

func (QualitySize) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Float("min_mb_per_minute").Min(0),
		field.Float("preferred_mb_per_minute").Min(0),
		field.Float("max_mb_per_minute").Positive().Optional().Nillable(),
	}
}

// EvaluationSettings holds the minimum free bytes for the movie workflow.
type EvaluationSettings struct{ ent.Schema }

func (EvaluationSettings) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Int64("minimum_free_bytes").NonNegative(),
	}
}

// ReleaseDecision is an append-only record for a matched release and target.
type ReleaseDecision struct{ ent.Schema }

func (ReleaseDecision) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.String("release_key").NotEmpty().Immutable(),
		field.String("indexer_id").NotEmpty().Immutable(),
		field.String("title").NotEmpty().Immutable(),
		field.Enum("target_kind").Values("slot", "rule").Immutable(),
		field.Int64("item_id").Positive().Immutable(),
		field.String("slot").NotEmpty().Immutable(),
		field.Int64("rule_id").Optional().Nillable().Immutable(),
		field.Ints("item_ids").Immutable(),
		field.Ints("gain_item_ids").Immutable(),
		field.Enum("verdict").Values("accept", "reject", "defer", "fallback", "grabbed").Immutable(),
		field.Strings("codes").Immutable(),
		field.JSON("params", []model.EvaluationFinding{}).Immutable(),
		field.Bytes("rank_key").Optional().Immutable(),
		field.Int64("profile_gen").NonNegative().Immutable(),
		field.Int64("library_gen").NonNegative().Immutable(),
		field.String("download_id").Optional().Nillable().Immutable(),
		field.Enum("source").Values("search", "rss", "grab").Immutable(),
		field.Time("created_at").Default(domainNow).Immutable(),
	}
}

func (ReleaseDecision) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("item_id", "slot", "created_at"),
		index.Fields("item_id", "id"),
		index.Fields("release_key", "indexer_id"),
		index.Fields("created_at"),
	}
}
