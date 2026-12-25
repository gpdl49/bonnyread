package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

type MediaFile struct{ ent.Schema }

func (MediaFile) Fields() []ent.Field {
	return []ent.Field{
		field.Int("movie_id").Positive().Immutable(),
		// A rescan follows a file moved within its root (IMP-079), so the
		// root-relative path is mutable; the root is not.
		field.String("path").NotEmpty(),
		field.String("root_id").Default("").Immutable(),
		field.String("candidate_id").Optional().Immutable(),
		// device:inode in hex. A rescan records it for move detection and
		// replaces it when a file at the same path is a different inode.
		field.String("file_key").Optional().Unique(),
		field.Enum("transfer").Values("in_place").Optional().Immutable(),
		field.Int64("size_bytes").NonNegative(),
		field.Enum("source").Values("import", "reindex", "library_import", "rescan").Immutable(),
		// DOM-064: a scan that no longer finds the file marks it missing; the
		// row is deleted after the grace period unless the file reappears.
		field.Enum("state").Values("present", "missing").Default("present"),
		field.Int64("missing_since_ms").Optional().Nillable(),
		// Modification time in Unix nanoseconds from the last scan; 0 until a
		// scan has seen the file (IMP-007).
		field.Int64("mtime_ns").Default(0),
		// Quality id a rescan derived for a changed file from its name and
		// probe (IMP-079 item 2, IMP-028). Empty until then: evaluation
		// parses the imported release title or file name instead.
		field.String("quality").Default(""),
		// catalog_file_id is the CatalogFile this legacy row is projected onto
		// (D20, RDM-005). Null until the projection runs or when the row has
		// no root.
		field.Int64("catalog_file_id").Optional().Nillable(),
	}
}

func (MediaFile) Indexes() []ent.Index {
	return []ent.Index{index.Fields("root_id", "path").Unique(), index.Fields("state")}
}
