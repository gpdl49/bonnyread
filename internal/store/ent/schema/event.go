package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

type Event struct{ ent.Schema }

func (Event) Fields() []ent.Field {
	return []ent.Field{
		field.String("type").NotEmpty().Immutable(),
		field.String("topic").NotEmpty().Immutable(),
		field.JSON("data", json.RawMessage{}).Immutable(),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}
