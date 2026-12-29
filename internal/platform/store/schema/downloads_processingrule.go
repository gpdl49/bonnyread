package schema

import (
	"encoding/json"

	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// ProcessingRule holds matching downloads for an external tool before import
// (05-downloads.md §11, D20, DLD-075). No rule exists by default. The scope
// column holds internal/domain/downloads/processing's Scope; the app validates it.
type ProcessingRule struct{ ent.Schema }

func (ProcessingRule) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().MaxLen(64).Immutable(),
		field.String("name").NotEmpty().MaxLen(200),
		field.Bool("enabled").Default(true),
		field.Int("priority").Default(0),
		field.JSON("scope", json.RawMessage{}).Optional(),
		field.Int64("timeout_seconds").Positive().Default(21600),
		field.Enum("on_timeout").Values("import_blocked", "fail", "import_unprocessed").Default("import_blocked"),
		field.Enum("on_failed").Values("import_blocked", "fail").Default("import_blocked"),
		field.Int("position").NonNegative().Default(0),
		field.Time("created_at").Default(domainNow).Immutable(),
		field.Time("updated_at").Default(domainNow).UpdateDefault(domainNow),
	}
}

func (ProcessingRule) Indexes() []ent.Index {
	return []ent.Index{index.Fields("enabled")}
}

// downloadStagingFields are the extraction and processing-hold columns of
// Download (05-downloads.md §10, §11 and its data model).
func downloadStagingFields() []ent.Field {
	return []ent.Field{
		// output_path is the client's absolute payload path recorded at
		// settled completion, which the extract job reads (DLD-068).
		field.String("output_path").Optional(),
		// staging_path is the bonnyread-owned directory that holds the
		// payload for import after extraction or a processing hold.
		field.String("staging_path").Optional(),
		field.Int64("extract_attempts").NonNegative().Default(0),
		// processing_rule_id is not a foreign key: a deleted rule leaves its
		// holds to the timeout with the defaults.
		field.String("processing_rule_id").Optional().Nillable(),
		field.Time("processing_at").Optional().Nillable(),
		field.Time("processing_deadline").Optional().Nillable(),
		field.JSON("processing_files", []model.ProcessingFile{}).Optional(),
	}
}
