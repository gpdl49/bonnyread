package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// RecycleBinSettings configures the recycle bin (06-import.md IMP-087,
// IMP-088). The row with id "global" applies to every root folder without
// its own row; a root folder's row, keyed by the root's id, replaces it.
type RecycleBinSettings struct{ ent.Schema }

func (RecycleBinSettings) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		// Absolute and outside every root. Null means no recycle bin: a
		// retired file is deleted after its replacement is recorded.
		field.String("path").Optional().Nillable(),
		field.Int("retention_days").Positive().Default(7),
		field.Bool("unmonitor_on_delete").Default(false),
		field.Time("updated_at").Default(time.Now),
	}
}

// RecycleEntry is a retired file in a recycle bin, purged after the
// retention with a recycle.purged event (IMP-088).
type RecycleEntry struct{ ent.Schema }

func (RecycleEntry) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		// Not a foreign key: an entry outlives its root folder until purged.
		field.String("root_folder_id").NotEmpty().Immutable(),
		// The retired file's path relative to its root.
		field.String("rel_path").NotEmpty().Immutable(),
		// The bin the entry was retired into, and the file's absolute path in it.
		field.String("bin").NotEmpty().Immutable(),
		field.String("bin_path").NotEmpty().Immutable(),
		field.Int64("size_bytes").NonNegative().Immutable(),
		field.String("content_key").Immutable(),
		field.Time("retired_at").Immutable(),
	}
}

func (RecycleEntry) Indexes() []ent.Index {
	return []ent.Index{index.Fields("retired_at"), index.Fields("root_folder_id")}
}
