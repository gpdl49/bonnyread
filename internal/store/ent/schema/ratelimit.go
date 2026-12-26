package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// RateLimitKey is one rate key of the shared limiter (PLT-126, PLT-127).
// next_slot_at and cooldown_until are coordination timestamps of global keys
// on PostgreSQL and use the database clock (PLT-006). SQLite keeps spacing
// and cooldown in memory (PLT-132).
type RateLimitKey struct{ ent.Schema }

func (RateLimitKey) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Annotation{Table: "rate_limit_key"}}
}

func (RateLimitKey) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").StorageKey("key").NotEmpty().MaxLen(255).Immutable(),
		field.Enum("scope").Values("global", "per_node"),
		field.Int64("interval_ms").NonNegative().Default(0),
		field.Time("next_slot_at"),
		field.Time("cooldown_until").Optional().Nillable(),
		field.String("cooldown_reason").Optional().Nillable(),
		field.JSON("quotas", json.RawMessage{}),
		field.JSON("lanes", json.RawMessage{}),
	}
}

func (RateLimitKey) Edges() []ent.Edge {
	return []ent.Edge{edge.To("usage", RateLimitUsage.Type).Annotations(entsql.OnDelete(entsql.Cascade))}
}

// RateLimitUsage counts requests of one lane in one bucket of a quota window
// (PLT-129). bucket_start is in Unix seconds. The unique index stands in for
// the composite primary key.
type RateLimitUsage struct{ ent.Schema }

func (RateLimitUsage) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Annotation{Table: "rate_limit_usage"}}
}

func (RateLimitUsage) Fields() []ent.Field {
	return []ent.Field{
		field.String("rate_key").StorageKey("key").MaxLen(255).Immutable(),
		field.String("quota").NotEmpty().Immutable(),
		field.Int64("bucket_start").Immutable(),
		field.String("lane").NotEmpty().Immutable(),
		field.Int("used").NonNegative().Default(0),
	}
}

func (RateLimitUsage) Edges() []ent.Edge {
	return []ent.Edge{edge.From("key", RateLimitKey.Type).Ref("usage").Field("rate_key").Unique().Required().Immutable()}
}

func (RateLimitUsage) Indexes() []ent.Index {
	return []ent.Index{index.Fields("rate_key", "quota", "bucket_start", "lane").Unique()}
}
