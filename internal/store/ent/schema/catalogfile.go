package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// CatalogFile is a library file of any kind, stored by root and root-relative
// path. Legacy movie MediaFile rows are projected here (media_files.catalog_file_id)
// until the movie read paths move over (RDM-005).
type CatalogFile struct{ ent.Schema }

func (CatalogFile) Fields() []ent.Field {
	return append(domainTimestamps(),
		field.Int64("id"),
		field.String("root_folder_id").NotEmpty().Immutable(),
		// Relative to the root, not to the title folder. A rename within the
		// root changes it.
		field.String("path").NotEmpty(),
		// The TitleSlot fixes both the title and the slot definition. Null
		// means unmapped, which includes files kept after their title is
		// removed.
		field.Int64("title_slot_id").Optional().Nillable().Immutable(),
		field.Int64("size_bytes").NonNegative(),
		// Null when the content has not been hashed.
		field.String("sha256").NotEmpty().Optional().Nillable(),
		// Set only after a successful subtitle probe, including empty results.
		field.String("subtitle_probe_key").Optional().Nillable(),
		field.Enum("state").Values("present", "missing").Default("present"),
		field.Time("missing_since").Optional().Nillable(),
	)
}

func (CatalogFile) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("root_folder", RootFolder.Type).Field("root_folder_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Restrict)),
		edge.To("title_slot", TitleSlot.Type).Field("title_slot_id").Unique().Immutable().
			Annotations(entsql.OnDelete(entsql.SetNull)),
		edge.From("links", CatalogFileLink.Type).Ref("file"),
	}
}

func (CatalogFile) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("root_folder_id", "path").Unique(),
		index.Fields("title_slot_id"),
	}
}

func (CatalogFile) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"catalog_file_missing_since": "((state = 'present' AND missing_since IS NULL) OR (state = 'missing' AND missing_since IS NOT NULL))",
		"catalog_file_relative_path": "path <> '' AND substr(path, 1, 1) <> '/'",
		"catalog_file_size":          "size_bytes >= 0",
	})}
}

// CatalogFileLink says that a file contains the item of an ItemSlot. A
// multi-episode file has one link for each episode.
//
// The link's ItemSlot must have the file's TitleSlot. Ent has no composite
// foreign keys, so the store checks this when it writes a link. It then holds,
// because both title_slot_id columns are immutable.
type CatalogFileLink struct{ ent.Schema }

func (CatalogFileLink) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.Int64("file_id").Immutable(),
		field.Int64("item_slot_id").Immutable(),
		field.Time("created_at").Default(domainNow).Immutable(),
	}
}

func (CatalogFileLink) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("file", CatalogFile.Type).Field("file_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
		edge.To("item_slot", ItemSlot.Type).Field("item_slot_id").Unique().Required().Immutable().
			Annotations(entsql.OnDelete(entsql.Cascade)),
	}
}

func (CatalogFileLink) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("file_id", "item_slot_id").Unique(),
		index.Fields("item_slot_id"),
	}
}
