package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type EgressProxy struct{ ent.Schema }

func (EgressProxy) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("name").NotEmpty().Unique(),
		field.Enum("kind").Values("http", "socks5"),
		field.String("url").NotEmpty(),
		field.String("username").Sensitive().Default(""),
		field.String("password").Sensitive().Default(""),
		field.Bool("is_default").Default(false),
		field.JSON("default_kinds", []string{}).Default([]string{"trackers"}).
			Annotations(entsql.Default(`["trackers"]`)),
		field.Int("version").Positive().Default(1),
	}
}

func (EgressProxy) Indexes() []ent.Index {
	return []ent.Index{index.Fields("is_default").Unique().Annotations(entsql.IndexWhere("is_default"))}
}

type Solver struct{ ent.Schema }

func (Solver) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("name").NotEmpty().Unique(),
		field.Enum("kind").Values("flaresolverr", "byparr"),
		field.String("url").NotEmpty(),
		field.Int("max_sessions").Min(1).Max(16).Default(2),
		field.Int("timeout_seconds").Min(1).Max(120).Default(30),
		field.Int("version").Positive().Default(1),
	}
}

type SolverClearance struct{ ent.Schema }

func (SolverClearance) Fields() []ent.Field {
	return []ent.Field{
		field.String("origin").Immutable(),
		field.String("egress").Immutable(),
		field.String("cookie").Sensitive().Default(""),
		field.String("user_agent").Default(""),
		field.Int64("expires_at_ms").Default(0),
		field.String("revision").Default(""),
		field.String("lock_holder").Optional().Nillable(),
		field.String("lock_solver_id").Optional().Nillable(),
		field.Int64("lock_until_ms").Default(0),
	}
}

func (SolverClearance) Indexes() []ent.Index {
	return []ent.Index{index.Fields("origin", "egress").Unique(), index.Fields("lock_solver_id", "lock_until_ms")}
}
