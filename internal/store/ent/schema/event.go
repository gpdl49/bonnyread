package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Event is a change-log row (PLT-067–068). The ID is the change-log sequence.
// On PostgreSQL, txid stores pg_current_xact_id() of the writing transaction so
// readers can deliver rows in (txid, id) order below the snapshot watermark.
type Event struct{ ent.Schema }

func (Event) Fields() []ent.Field {
	return []ent.Field{
		field.String("type").NotEmpty().Immutable(),
		field.String("topic").NotEmpty().Immutable(),
		field.JSON("data", json.RawMessage{}).Immutable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Int64("txid").Optional().Nillable().Immutable(),
		field.JSON("audience", json.RawMessage{}).Optional().Immutable(),
		field.String("origin_node").Default("").Immutable(),
	}
}

func (Event) Indexes() []ent.Index {
	return []ent.Index{index.Fields("txid", "id")}
}
