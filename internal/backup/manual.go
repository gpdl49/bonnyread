package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ResolveManualDestination maps an operator-provided CLI path to a concrete archive file.
// A directory receives bonnyread-<version>-<timestamp>.tar.zst inside it.
func ResolveManualDestination(destination, appVersion string, at time.Time) (string, error) {
	destination, err := filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	if stat, err := os.Stat(destination); err == nil && stat.IsDir() {
		return filepath.Join(destination, ArchiveFilename(appVersion, at)), nil
	}
	if strings.HasSuffix(strings.ToLower(destination), ".tar.zst") {
		return destination, nil
	}
	return "", fmt.Errorf("manual backup destination must be a .tar.zst file or an existing directory (got %q)", destination)
}

// CreateManualPhysicalArchive builds a PLT-109 tarball at destination using meta.
func CreateManualPhysicalArchive(ctx context.Context, db *sql.DB, destination string, meta Meta) error {
	path, err := ResolveManualDestination(destination, meta.AppVersion, meta.CreatedAt)
	if err != nil {
		return err
	}
	meta.Kind = KindManual
	return CreatePhysicalSQLite(ctx, db, path, meta)
}

// IsLegacyRawDestination reports whether destination requests a single-file VACUUM INTO snapshot.
func IsLegacyRawDestination(destination string) bool {
	lower := strings.ToLower(destination)
	return strings.HasSuffix(lower, ".sqlite3") || (strings.HasSuffix(lower, ".db") && !strings.Contains(lower, ".tar."))
}
