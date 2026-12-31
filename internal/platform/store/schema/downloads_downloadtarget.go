package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	entschema "entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// DownloadTarget is one (Item, SlotDefinition) a Download is meant to fill,
// with its outcome (D20, DLD-047). A Download has one or more targets and no
// slot column of its own: its slots are its targets' slots. An InFlight
// incumbent is a pending target of a non-terminal Download (EVL-061).
type DownloadTarget struct{ ent.Schema }

func (DownloadTarget) Fields() []ent.Field {
	return []ent.Field{
		field.Int64("id"),
		field.String("download_id").NotEmpty().Immutable(),
		field.Int64("item_id").Immutable(),
		field.String("slot_definition_id").NotEmpty().Immutable(),
		// The ItemSlot of (item_id, slot_definition_id). Ent has no composite
		// foreign keys, so the store writes all three together; they then
		// agree, because all three are immutable.
		field.Int64("item_slot_id").Immutable(),
		field.Enum("outcome").Values("pending", "imported", "not_wanted", "rejected", "skipped", "superseded").Default("pending"),
		// The typed rejection reason when the outcome is rejected.
		field.String("reason").NotEmpty().Optional().Nillable(),
		// Snapshot the replacement's title so history survives its removal.
		field.String("replacement_title").Optional().Nillable(),
		// The library file an imported target produced (DLD-047).
		field.Int64("media_file_id").Optional().Nillable(),
		// The import journal of a target other than the Download's first
		// (EVL-090): its slot's root and the library path planned for it
		// before any placement. The first target's journal is on the
		// Download. Not a foreign key, like downloads.root_folder_id.
		field.String("root_folder_id").NotEmpty().Optional().Nillable(),
		field.String("library_path").NotEmpty().Optional().Nillable(),
		// The retire set of an upgrade (06-import.md IMP-041, IMP-044):
		// the slot's existing files this target's placement replaces,
		// journaled before any of them is retired.
		field.JSON("retire", []model.RetiredFile{}).Optional(),
		field.Time("created_at").Default(domainNow).Immutable(),
	}
}

func (DownloadTarget) Edges() []ent.Edge {
	restrict := entsql.OnDelete(entsql.Restrict)
	return []ent.Edge{
		edge.From("download", Download.Type).Ref("targets").Field("download_id").Unique().Required().Immutable(),
		edge.To("item", Item.Type).Field("item_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("slot_definition", SlotDefinition.Type).Field("slot_definition_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("item_slot", ItemSlot.Type).Field("item_slot_id").Unique().Required().Immutable().Annotations(restrict),
		edge.To("media_file", CatalogFile.Type).Field("media_file_id").Unique().Annotations(entsql.OnDelete(entsql.SetNull)),
	}
}

func (DownloadTarget) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("download_id", "item_id", "slot_definition_id").Unique(),
		index.Fields("item_id", "slot_definition_id", "outcome"),
		index.Fields("item_slot_id", "outcome"),
		index.Fields("media_file_id"),
	}
}

func (DownloadTarget) Annotations() []entschema.Annotation {
	return []entschema.Annotation{entsql.Checks(map[string]string{
		"download_target_reason":     "(outcome = 'rejected') OR reason IS NULL",
		"download_target_media_file": "(outcome = 'imported') OR media_file_id IS NULL",
	})}
}
