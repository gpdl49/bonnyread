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

// ResolvePhysicalDestination keeps the archive suffix aligned with encryption.
func ResolvePhysicalDestination(destination string, meta Meta) (string, error) {
	if meta.Passphrase == "" {
		return ResolveManualDestination(destination, meta.AppVersion, meta.CreatedAt)
	}
	path, err := filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	if stat, err := os.Stat(path); err == nil && stat.IsDir() {
		return filepath.Join(path, ArchiveFilename(meta.AppVersion, meta.CreatedAt)+".age"), nil
	}
	if !strings.HasSuffix(path, ".tar.zst.age") {
		return "", fmt.Errorf("encrypted backup destination must be a .tar.zst.age file or an existing directory")
	}
	return path, nil
}

// CreateManualPhysicalArchive builds a PLT-109 tarball at destination using meta.
func CreateManualPhysicalArchive(ctx context.Context, db *sql.DB, destination string, meta Meta) error {
	path, err := ResolvePhysicalDestination(destination, meta)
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
