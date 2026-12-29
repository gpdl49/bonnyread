package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// Credential stores one installation-scoped secret for a metadata source
// (MET-085, MET-086, design/metadata-and-subtitles.md §A10). An Admin sets
// the user-origin API key and PIN; project-origin keys are compiled in
// (internal/platform/projectkeys) and never stored, but tokens obtained with them
// are, as origin "project". Backups omit the table.
type Credential struct{ ent.Schema }

func (Credential) Fields() []ent.Field {
	return []ent.Field{
		field.String("source").NotEmpty().Immutable(),
		field.Enum("origin").Values("project", "user").Immutable(),
		field.Enum("kind").Values("api_key", "pin", "token").Immutable(),
		field.String("secret").Sensitive().Default(""),
		field.Time("expires_at").Optional().Nillable(),
		// Outcome of the most recent credential test (§A10).
		field.Enum("status").Values("unknown", "valid", "invalid").Default("unknown"),
		field.Time("last_validated_at").Optional().Nillable(),
	}
}

func (Credential) Indexes() []ent.Index {
	return []ent.Index{index.Fields("source", "origin", "kind").Unique()}
}
