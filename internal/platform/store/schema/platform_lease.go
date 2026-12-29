package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Lease is a named long-lived singleton claim (PLT-055, PLT-056). Times are
// Unix milliseconds on the database clock (PLT-006). The token increases on
// every acquisition and fences writes made by the holder (PLT-058).
// wanted_until_ms is refreshed by followers so a pool counts only the
// leases some node still wants (PLT-060).
type Lease struct{ ent.Schema }

func (Lease) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(255).Immutable(),
		field.String("holder_node").Default(""),
		field.Int64("token").Default(0),
		field.Int64("acquired_at_ms").Default(0),
		field.Int64("renewed_at_ms").Default(0),
		field.Int64("expires_at_ms").Default(0),
		field.Int64("wanted_until_ms").Default(0),
	}
}

// LeaseMember records a node's participation in a lease pool for the
// spread rule (PLT-060). The ID is the pool and node joined by a space.
type LeaseMember struct{ ent.Schema }

func (LeaseMember) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.String("pool").NotEmpty().Immutable(),
		field.String("node_id").NotEmpty().Immutable(),
		field.Int64("heartbeat_at_ms").Default(0),
	}
}

func (LeaseMember) Indexes() []ent.Index {
	return []ent.Index{index.Fields("pool", "heartbeat_at_ms")}
}

// WatcherNode recorded participation in PostgreSQL watcher lease balancing
// before lease_members. Older nodes still write it during a rolling upgrade.
type WatcherNode struct{ ent.Schema }

func (WatcherNode) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		field.Int64("heartbeat_at_ms"),
	}
}
