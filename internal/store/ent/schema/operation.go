package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

type Operation struct{ ent.Schema }

func (Operation) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").MaxLen(255).NotEmpty().Immutable(),
		field.String("request_hash").NotEmpty().Immutable(),
		field.Int("status").Positive().Immutable(),
		field.String("location").Optional().Immutable(),
		field.JSON("response", json.RawMessage{}).Immutable(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}
