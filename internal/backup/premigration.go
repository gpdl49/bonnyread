package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/storage"
)

// BackupsDir is the default backup location under the live state directory (first-live STATE_DIR).
func BackupsDir(stateDirectory string) string {
	return filepath.Join(stateDirectory, "backups")
}

// PreMigrationFilename returns DEP-093's standalone snapshot name inside backups/.
func PreMigrationFilename(pendingMigrationVersion string, at time.Time) string {
	return fmt.Sprintf("pre-%s-%s.db", pendingMigrationVersion, at.UTC().Format("20060102T150405Z"))
}

// PreMigrationSnapshot runs quick_check and writes backups/pre-<version>-<timestamp>.db via VACUUM INTO.
// The live database remains bonnyread.sqlite3 in the state directory; the snapshot is a standalone file.
//
// If a snapshot for the same second already exists (startup retry after backup succeeded but migration
// did not), the existing file is left in place and the path is returned without error.
func PreMigrationSnapshot(ctx context.Context, state *storage.SQLite, stateDirectory, pendingMigrationVersion string, at time.Time) (string, error) {
	if err := QuickCheck(ctx, state.DB); err != nil {
		return "", err
	}
	directory := BackupsDir(stateDirectory)
	if err := os.MkdirAll(directory, 0750); err != nil {
		return "", fmt.Errorf("create backups directory: %w", err)
	}
	destination := filepath.Join(directory, PreMigrationFilename(pendingMigrationVersion, at))
	if err := state.Backup(ctx, destination); err != nil {
		if errors.Is(err, os.ErrExist) {
			return destination, nil
		}
		return "", err
	}
	return destination, nil
}
