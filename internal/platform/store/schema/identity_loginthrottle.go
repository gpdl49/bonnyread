package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// LoginThrottle counts failed credential checks for one throttle key
// (IAM-058). The key is the SHA-256 of "ip:<addr>", "user:<folded name>" or
// "ipuser:<addr>:<folded name>", so the table holds no addresses or names.
// Rows live in the catalog, so every process sees the same counters and they
// survive restarts.
type LoginThrottle struct{ ent.Schema }

func (LoginThrottle) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(), // The hashed key.
		field.Int("failures").Default(0).NonNegative(),
		// Start of the current 15-minute counting window.
		field.Time("window_start"),
		// Further checks for the key are refused until then.
		field.Time("blocked_until").Optional().Nillable(),
	}
}

func (LoginThrottle) Indexes() []ent.Index {
	return []ent.Index{index.Fields("window_start")}
}
