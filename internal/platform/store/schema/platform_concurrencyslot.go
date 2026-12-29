package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// ConcurrencySlot is one of a concurrency key's slots (PLT-033): a key with
// limit N has rows "<key>#0" to "<key>#N-1", and a job attempt holds at most
// one of them while lock_until_ms is ahead of the database clock. Holders
// renew the claim while they work, so a dead node's slot frees itself.
// Library jobs use the key lib:title:<title_id> with one slot (IMP-093) and
// lib:root:<root_id> with the per-root limit (IMP-094).
type ConcurrencySlot struct{ ent.Schema }

func (ConcurrencySlot) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(255).Immutable(),
		field.String("lock_holder").Optional().Nillable(),
		field.Int64("lock_until_ms").Default(0),
	}
}
