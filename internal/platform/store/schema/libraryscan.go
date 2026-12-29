package schema

import (
	"encoding/json"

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

// LibraryScan is the scan state and schedule of one root folder (IMP-079,
// IMP-081, IMP-082). The row is created on the first scan of the root.
type LibraryScan struct{ ent.Schema }

func (LibraryScan) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(64).Immutable(), // root folder ID
		field.Enum("status").Values("idle", "queued", "running", "completed", "failed", "root_unavailable", "root_empty").Default("idle"),
		field.Enum("mode").Values("full", "light", "targeted").Default("full"),
		field.String("trigger").Default(""),
		field.Int64("queued_at_ms").Optional().Nillable(),
		field.Int64("started_at_ms").Optional().Nillable(),
		field.Int64("finished_at_ms").Optional().Nillable(),
		field.Int64("last_full_at_ms").Optional().Nillable(),
		// Counts of the last finished scan (library.scan_completed).
		field.JSON("counts", json.RawMessage{}).Optional(),
		field.String("error").Default(""),
		field.Bool("watch").Default(true),
		field.Int64("interval_s").Positive().Default(12 * 60 * 60),
		// light_interval_s separates light (mtime-only) passes between full
		// scans (IMP-081).
		field.Int64("light_interval_s").Positive().Default(60 * 60),
		field.Int64("version").Positive().Default(1),
	}
}

// UnmappedFile is a video file on disk that the catalog does not link to a
// movie: a new file in a known item folder that was not auto-accepted, or a
// file in a folder outside every item folder (IMP-079 items 3 and 4). A
// full scan of the root replaces the root's rows.
type UnmappedFile struct{ ent.Schema }

func (UnmappedFile) Fields() []ent.Field {
	return []ent.Field{
		field.String("root_id").NotEmpty().Immutable(),
		field.String("path").NotEmpty().Immutable(),
		field.String("folder").Default("").Immutable(),
		field.Enum("reason").Values("item_folder", "new_folder"),
		field.Int64("item_id").Optional().Nillable(),
		field.Int64("size_bytes").NonNegative(),
		field.Int64("mtime_ns").Default(0),
		field.Int64("first_seen_ms"),
		field.Int64("last_seen_ms"),
	}
}

func (UnmappedFile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("root_id", "path").Unique()}
}
