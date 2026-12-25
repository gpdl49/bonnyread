package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/field"
)

// BackupSettings holds backup settings in one row (id "backup"). A missing
// row means the defaults.
type BackupSettings struct{ ent.Schema }

func (BackupSettings) Fields() []ent.Field {
	return []ent.Field{
		field.String("id").NotEmpty().Immutable(),
		// external_backup_acknowledged_at records when an administrator
		// confirmed that external tooling backs up PostgreSQL (DEP-084).
		// Nil means unconfirmed.
		field.Time("external_backup_acknowledged_at").Optional().Nillable(),
		field.String("external_backup_acknowledged_by").Optional(),
		field.Int("version").Positive().Default(1),
	}
}
