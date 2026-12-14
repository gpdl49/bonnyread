package backup

import (
	"context"
	"database/sql"
)

// CurrentSchemaVersion returns the latest applied Atlas migration version, or "" when none exist.
func CurrentSchemaVersion(ctx context.Context, db *sql.DB) (string, error) {
	var version string
	err := db.QueryRowContext(ctx, "SELECT version FROM bonnyread_atlas_revisions ORDER BY version DESC LIMIT 1").Scan(&version)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return version, err
}
