package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"

	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

// CopySQLiteToPostgres holds the offline SQLite writer lock while copying from
// a read-only connection. Older SQLite catalogs are upgraded on a scratch copy.
func CopySQLiteToPostgres(ctx context.Context, path string, target DatabaseConfig) (map[string]int64, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("SQLite source must be a database file")
	}
	directory := filepath.Dir(path)
	lock, err := storage.LockStateDir(directory)
	if err != nil {
		return nil, err
	}
	defer storage.UnlockStateDir(lock)
	if backup.RestorePending(directory) {
		return nil, backup.ErrRestorePending
	}
	sourceURL := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	source, err := sql.Open("sqlite", sourceURL.String())
	if err != nil {
		return nil, err
	}
	defer source.Close()
	source.SetMaxOpenConns(1)
	sourceVersion, err := backup.CurrentSchemaVersion(ctx, source)
	if err != nil {
		return nil, fmt.Errorf("read SQLite source schema: %w", err)
	}
	sqliteVersions, err := SchemaVersions()
	if err != nil {
		return nil, err
	}
	if !slices.Contains(sqliteVersions, sourceVersion) {
		return nil, fmt.Errorf("%w: SQLite source", backup.ErrSchemaUnknown)
	}
	dst, closeTarget, err := target.OpenPostgresDB(ctx)
	if err != nil {
		return nil, err
	}
	defer closeTarget()
	targetVersion, err := backup.CurrentSchemaVersion(ctx, dst)
	if err != nil {
		return nil, errors.New("PostgreSQL target must be prepared with bonnyread migrate up")
	}
	postgresVersions, err := schemaVersions(dialect.Postgres)
	if err != nil {
		return nil, err
	}
	if targetVersion != postgresVersions[len(postgresVersions)-1] {
		return nil, errors.New("PostgreSQL target must have this build's catalog schema")
	}

	scratch, err := os.MkdirTemp("", "bonnyread-copy-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	baseline, err := Open(ctx, filepath.Join(scratch, "reference"))
	if err != nil {
		return nil, err
	}
	defer baseline.Close()
	if sourceVersion != sqliteVersions[len(sqliteVersions)-1] {
		upgradedDir := filepath.Join(scratch, "upgrade")
		if err := os.Mkdir(upgradedDir, 0700); err != nil {
			return nil, err
		}
		if _, err := source.ExecContext(ctx, "VACUUM INTO ?", filepath.Join(upgradedDir, storage.DatabaseName)); err != nil {
			return nil, fmt.Errorf("snapshot SQLite source: %w", err)
		}
		upgraded, err := Open(ctx, upgradedDir)
		if err != nil {
			return nil, fmt.Errorf("upgrade SQLite snapshot: %w", err)
		}
		defer upgraded.Close()
		return backup.CopyToPostgres(ctx, upgraded.State.DB, dst, baseline.State.DB, targetVersion)
	}
	return backup.CopyToPostgres(ctx, source, dst, baseline.State.DB, targetVersion)
}
