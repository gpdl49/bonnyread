package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Schedule is a row that enqueues a job when due (PLT-046–054). Times are
// database-clock epoch milliseconds (PLT-006). System schedules are declared
// by modules; per-entity schedules carry their owner; per-node schedules
// carry node_id and enqueue node-affine jobs.
type Schedule struct{ ent.Schema }

func (Schedule) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(255).Immutable(), // the schedule key
		field.String("job_kind").NotEmpty(),
		field.JSON("args", json.RawMessage{}).Optional(),
		field.Enum("spec_kind").Values("interval", "cron", "manual"),
		field.String("spec").Default(""),
		field.String("tz").Default(""),
		field.Int("jitter_pct").Default(0),
		field.Bool("enabled").Default(true),
		field.Int64("next_run_at_ms").Default(0),
		field.Int64("last_enqueued_at_ms").Default(0),
		field.Int64("last_job_id").Optional().Nillable(),
		field.String("owner_type").Default(""),
		field.String("owner_id").Default(""),
		field.String("node_id").Default(""),
		field.Enum("overlap").Values("skip", "queue_one").Default("skip"),
		field.Bool("system").Default(false),
		// overridden marks a system schedule whose spec a user changed; boot
		// upserts then leave its spec alone (PLT-046).
		field.Bool("overridden").Default(false),
	}
}

func (Schedule) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("enabled", "next_run_at_ms"),
		index.Fields("owner_type", "owner_id"),
		index.Fields("node_id"),
	}
}
