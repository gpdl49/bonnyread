package backup

import (
	"context"
	"database/sql"
	"slices"

	"entgo.io/ent/dialect/sql/schema"
)

// migrationSeededTables hold rows that a migration inserts into every new
// catalog (the default movie profile and its custom format, the default
// backlog rule, and the default download and file-content policies). A
// logical import replaces them with the archive's rows, so a freshly migrated
// catalog still counts as empty.
var migrationSeededTables = []string{
	"quality_profiles", "custom_formats", "custom_format_conditions", "profile_scores", "slot_profiles", "backlog_rules",
	"download_policies", "download_policy_settings", "file_content_policies",
}

// clearMigrationSeeds checks that every other catalog table is empty, then
// deletes the seeded rows in reverse dependency order. It runs inside the
// import transaction, so a refused import leaves the seeds in place.
func clearMigrationSeeds(ctx context.Context, tx *sql.Tx, tables []*schema.Table) error {
	names := make([]string, len(tables))
	for i, table := range tables {
		names[i] = table.Name
	}
	if err := checkImportTarget(ctx, tx, names); err != nil {
		return err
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

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// checkImportTarget refuses a catalog with rows outside the migration seeds.
func checkImportTarget(ctx context.Context, db queryer, tables []string) error {
	for _, table := range tables {
		if slices.Contains(migrationSeededTables, table) {
			continue
		}
		var exists bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+identifier(table)+")").Scan(&exists); err != nil {
			return err
		}
		if exists {
			return ErrImportTargetNotEmpty
		}
	}
	return nil
}
