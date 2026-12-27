package schema

import (
	"encoding/json"
	"time"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// ProbeResult is the database probe cache (06-import.md IMP-010–012): one
// VideoProber result per ContentKey, shared by every consumer. A row whose
// schema_version is below the prober's is stale and is probed again when
// next read, never all at start-up.
type ProbeResult struct{ ent.Schema }

func (ProbeResult) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		// content_key is libraryscan.ContentKey: device, inode, size and
		// mtime, or size, mtime and a sampled hash without stable inodes.
		field.String("content_key").NotEmpty().Immutable(),
		field.Int("schema_version").Positive(),
		// result is a libraryscan.MediaInfo as JSON.
		field.JSON("result", json.RawMessage{}),
		field.Time("probed_at").Default(time.Now),
	}
}

func (ProbeResult) Indexes() []ent.Index {
	return []ent.Index{index.Fields("content_key").Unique(), index.Fields("probed_at")}
}
