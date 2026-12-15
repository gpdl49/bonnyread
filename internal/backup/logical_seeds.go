package backup

import (
	"context"
	"database/sql"
	"slices"

	"entgo.io/ent/dialect/sql/schema"
)

// migrationSeededTables hold rows that a migration inserts into every new
// catalog (the default movie profile and its custom format). A logical import
// replaces them with the archive's rows, so a freshly migrated catalog still
// counts as empty.
var migrationSeededTables = []string{
	"quality_profiles", "custom_formats", "custom_format_conditions", "profile_scores", "slot_profiles",
}

// clearMigrationSeeds checks that every other catalog table is empty, then
// deletes the seeded rows in reverse dependency order. It runs inside the
// import transaction, so a refused import leaves the seeds in place.
func clearMigrationSeeds(ctx context.Context, tx *sql.Tx, tables []*schema.Table) error {
	for _, table := range tables {
		if slices.Contains(migrationSeededTables, table.Name) {
			continue
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+identifier(table.Name)+")").Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrImportTargetNotEmpty
		}
	}
	for i := len(tables) - 1; i >= 0; i-- {
		if !slices.Contains(migrationSeededTables, tables[i].Name) {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+identifier(tables[i].Name)); err != nil {
			return err
		}
	}
	return nil
}
