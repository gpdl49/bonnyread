package store

import (
	"bytes"
	"context"
	"database/sql"
	"embed"
	"encoding/gob"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/storage"
)

//go:embed migrations/*.sql migrations/atlas.sum
var migrationFiles embed.FS

// migrateState runs while the process holds SQLite's state-directory writer
// lock. A failed migration prevents either workers or HTTP from starting.
func migrateState(ctx context.Context, state *storage.SQLite, stateDirectory string) error {
	pending, err := pendingCatalogMigrations(ctx, state.DB)
	if err != nil {
		return err
	}
	if len(pending) > 0 {
		if _, err := backup.PreMigrationSnapshot(ctx, state, stateDirectory, pending[0], time.Now().UTC()); err != nil {
			return fmt.Errorf("pre-migration backup: %w", err)
		}
	}
	if err := migrateCatalog(ctx, state.DB); err != nil {
		return fmt.Errorf("migrate catalog: %w", err)
	}
	riverMigration, err := rivermigrate.New(riversqlite.New(state.DB), nil)
	if err != nil {
		return err
	}
	if _, err := riverMigration.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		return fmt.Errorf("migrate River queue: %w", err)
	}
	return nil
}

func embeddedMigrationDir() (*migrate.MemDir, error) {
	dir := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name != "atlas.sum" && !strings.HasSuffix(name, ".sql") {
			continue
		}
		data, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return nil, err
		}
		if err := dir.WriteFile(name, data); err != nil {
			return nil, err
		}
	}
	return dir, nil
}

func pendingCatalogMigrations(ctx context.Context, db *sql.DB) ([]string, error) {
	dir, err := embeddedMigrationDir()
	if err != nil {
		return nil, err
	}
	available, err := dir.Files()
	if err != nil {
		return nil, err
	}
	applied, err := readAppliedMigrationVersions(ctx, db)
	if err != nil {
		return nil, err
	}
	var pending []string
	for _, file := range available {
		version := file.Version()
		if !applied[version] {
			pending = append(pending, version)
		}
	}
	return pending, nil
}

func readAppliedMigrationVersions(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	applied := make(map[string]bool)
	rows, err := db.QueryContext(ctx, "SELECT version FROM bonnyread_atlas_revisions")
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return applied, nil
		}
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var version string
		if err := rows.Scan(&version); err != nil {
			return nil, err
		}
		applied[version] = true
	}
	return applied, rows.Err()
}

func migrateCatalog(ctx context.Context, db *sql.DB) error {
	dir, err := embeddedMigrationDir()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS bonnyread_atlas_revisions (version TEXT PRIMARY KEY NOT NULL, revision BLOB NOT NULL)"); err != nil {
		return err
	}
	driver, err := atlassqlite.Open(tx)
	if err != nil {
		return err
	}
	ledger := revisionLedger{tx: tx}
	executor, err := migrate.NewExecutor(driver, dir, ledger)
	if err != nil {
		return err
	}
	available, err := dir.Files()
	if err != nil {
		return err
	}
	revisions, err := ledger.ReadRevisions(ctx)
	if err != nil {
		return err
	}
	versions := make(map[string]bool, len(available))
	for _, file := range available {
		versions[file.Version()] = true
	}
	for _, revision := range revisions {
		if !versions[revision.Version] {
			return fmt.Errorf("database migration %s is unavailable in this build", revision.Version)
		}
	}
	if err := executor.ExecuteN(ctx, 0); err != nil && !errors.Is(err, migrate.ErrNoPendingFiles) {
		return err
	}
	return tx.Commit()
}

type revisionLedger struct {
	tx *sql.Tx
}

func (ledger revisionLedger) Ident() *migrate.TableIdent {
	return &migrate.TableIdent{Name: "bonnyread_atlas_revisions"}
}

func (ledger revisionLedger) ReadRevisions(ctx context.Context) ([]*migrate.Revision, error) {
	rows, err := ledger.tx.QueryContext(ctx, "SELECT revision FROM bonnyread_atlas_revisions ORDER BY version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var revisions []*migrate.Revision
	for rows.Next() {
		revision, err := readRevision(rows)
		if err != nil {
			return nil, err
		}
		revisions = append(revisions, revision)
	}
	return revisions, rows.Err()
}

func (ledger revisionLedger) ReadRevision(ctx context.Context, version string) (*migrate.Revision, error) {
	row := ledger.tx.QueryRowContext(ctx, "SELECT revision FROM bonnyread_atlas_revisions WHERE version = ?", version)
	revision, err := readRevision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, migrate.ErrRevisionNotExist
	}
	return revision, err
}

func readRevision(row interface{ Scan(...any) error }) (*migrate.Revision, error) {
	var data []byte
	if err := row.Scan(&data); err != nil {
		return nil, err
	}
	var revision migrate.Revision
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&revision); err != nil {
		return nil, err
	}
	return &revision, nil
}

func (ledger revisionLedger) WriteRevision(ctx context.Context, revision *migrate.Revision) error {
	var encoded bytes.Buffer
	if err := gob.NewEncoder(&encoded).Encode(revision); err != nil {
		return err
	}
	_, err := ledger.tx.ExecContext(ctx, "INSERT INTO bonnyread_atlas_revisions (version, revision) VALUES (?, ?) ON CONFLICT(version) DO UPDATE SET revision = excluded.revision", revision.Version, encoded.Bytes())
	return err
}

func (ledger revisionLedger) DeleteRevision(ctx context.Context, version string) error {
	_, err := ledger.tx.ExecContext(ctx, "DELETE FROM bonnyread_atlas_revisions WHERE version = ?", version)
	return err
}
