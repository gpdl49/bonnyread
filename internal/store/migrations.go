package store

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"slices"
	"strings"

	"ariga.io/atlas/sql/migrate"
	atlaspostgres "ariga.io/atlas/sql/postgres"
	atlasschema "ariga.io/atlas/sql/schema"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

//go:embed migrations migrations_postgres
var migrationFiles embed.FS

// migrateState runs while the process holds SQLite's state-directory writer
// lock (another running instance cannot open the catalog). A failed migration
// prevents either workers or HTTP from starting.
func migrateState(ctx context.Context, state *storage.SQLite, stateDirectory string, options BackupOptions) error {
	plan, err := migrationPlanFor(ctx, state.DB)
	if err != nil {
		return err
	}
	if plan.NeedsSnapshot {
		if err := preMigrationBackup(ctx, state, stateDirectory, plan.SnapshotLabel, options); err != nil {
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
	if plan.NeedsSnapshot {
		return prunePreMigrationBackups(stateDirectory, options)
	}
	return nil
}

func embeddedMigrationDir() (*migrate.MemDir, error) {
	return catalogMigrationDir(dialect.SQLite)
}

func catalogMigrationDir(engine string) (*migrate.MemDir, error) {
	path := "migrations"
	if engine == dialect.Postgres {
		path = "migrations_postgres"
	}
	dir := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, path)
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
		data, err := migrationFiles.ReadFile(path + "/" + name)
		if err != nil {
			return nil, err
		}
		if err := dir.WriteFile(name, data); err != nil {
			return nil, err
		}
	}
	return dir, nil
}

// SchemaVersions returns the embedded Atlas catalog migration versions in
// migration order, without opening or migrating a database.
func SchemaVersions() ([]string, error) {
	return schemaVersions(dialect.SQLite)
}

func schemaVersions(engine string) ([]string, error) {
	dir, err := catalogMigrationDir(engine)
	if err != nil {
		return nil, err
	}
	if err := migrate.Validate(dir); err != nil {
		return nil, err
	}
	files, err := dir.Files()
	if err != nil {
		return nil, err
	}
	versions := make([]string, 0, len(files))
	for _, file := range files {
		versions = append(versions, file.Version())
	}
	return versions, nil
}

func migrateCatalog(ctx context.Context, db *sql.DB) error {
	return migrateCatalogDialect(ctx, db, dialect.SQLite, "")
}

// migrateCatalogTo applies the embedded SQLite catalog migrations up to and
// including version, or every pending migration when version is empty.
func migrateCatalogTo(ctx context.Context, db *sql.DB, version string) error {
	return migrateCatalogDialect(ctx, db, dialect.SQLite, version)
}

func migrateCatalogDialect(ctx context.Context, db *sql.DB, engine, version string) error {
	dir, err := catalogMigrationDir(engine)
	if err != nil {
		return err
	}
	return migrateCatalogDir(ctx, db, engine, version, dir)
}

func migrateCatalogDir(ctx context.Context, db *sql.DB, engine, version string, dir migrate.Dir) error {
	err := migrateCatalogBatch(ctx, db, engine, version, dir, engine == dialect.SQLite)
	if !errors.Is(err, errCatalogRebuildPending) {
		return err
	}
	if err := migrateAdultCatalogSQLite(ctx, db, dir); err != nil {
		return err
	}
	if version == removeAdultCatalogVersion {
		return nil
	}
	return migrateCatalogBatch(ctx, db, engine, version, dir, false)
}

const removeAdultCatalogVersion = "20261229440000"

var errCatalogRebuildPending = errors.New("SQLite catalog rebuild pending")

// SQLite cannot change an item's CHECK constraint in place. Rebuild the
// table on one connection with foreign keys suspended to prevent DROP TABLE
// from cascading to its children. The SQL checks every foreign key before
// the transaction commits.
func migrateAdultCatalogSQLite(ctx context.Context, db *sql.DB, dir migrate.Dir) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return err
	}
	defer func() {
		if _, restoreErr := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys = ON"); restoreErr != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			err = errors.Join(err, restoreErr)
		}
	}()
	return migrateCatalogBatch(ctx, conn, dialect.SQLite, removeAdultCatalogVersion, dir, false)
}

func migrateCatalogBatch(ctx context.Context, db interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}, engine, version string, dir migrate.Dir, stopBeforeRebuild bool) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	postgres := engine == dialect.Postgres
	binary := "BLOB"
	if postgres {
		binary = "BYTEA"
	}
	if _, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS bonnyread_atlas_revisions (version TEXT PRIMARY KEY NOT NULL, revision "+binary+" NOT NULL)"); err != nil {
		return err
	}
	var driver migrate.Driver
	if postgres {
		var pg migrate.Driver
		pg, err = atlaspostgres.Open(tx)
		driver = postgresCatalogDriver{Driver: pg}
	} else {
		driver, err = atlassqlite.Open(tx)
	}
	if err != nil {
		return err
	}
	available, err := dir.Files()
	if err != nil {
		return err
	}
	revisions, err := readRevisionHistory(ctx, tx)
	if err != nil {
		return err
	}
	if err := checkRevisionHistory(available, revisions); err != nil {
		return err
	}
	compatible := make(map[string]bool, len(available))
	for _, file := range available {
		compatible[file.Version()] = !hasPrereleaseException(file.Bytes()) && checkExpandOnly(file) == nil
	}
	ledger := revisionLedger{tx: tx, postgres: postgres, compatible: compatible}
	executor, err := migrate.NewExecutor(driver, dir, ledger)
	if err != nil {
		return err
	}
	if postgres && len(available) > len(revisions) {
		slog.Warn("Applying PostgreSQL catalog migrations. Recovery requires an operator-managed backup.")
	}
	steps := movieMigrationSteps{tx: tx, postgres: postgres, recorded: map[string]bool{}}
	for _, revision := range revisions {
		steps.recorded[revision.Version] = true
	}
	rebuildPending := false
	if stopBeforeRebuild && !steps.recorded[removeAdultCatalogVersion] &&
		(version == "" || version >= removeAdultCatalogVersion) {
		for i, file := range available {
			if file.Version() == removeAdultCatalogVersion {
				if i == 0 {
					return errors.New("SQLite catalog rebuild requires its preceding migration")
				}
				version = available[i-1].Version()
				rebuildPending = true
				break
			}
		}
	}
	if err := steps.beforeLegacyDrop(ctx, executor, available, version); err != nil {
		return err
	}
	if version == "" {
		err = executor.ExecuteN(ctx, 0)
	} else if !steps.recorded[version] {
		err = executor.ExecuteTo(ctx, version)
	}
	if err != nil && !errors.Is(err, migrate.ErrNoPendingFiles) {
		return err
	}
	if err := steps.afterMovieItemIDs(ctx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if rebuildPending {
		return errCatalogRebuildPending
	}
	return nil
}

// The bound catalog is the active search-path schema. Atlas's raw driver
// otherwise checks every schema in the database when starting from scratch.
type postgresCatalogDriver struct{ migrate.Driver }

func (driver postgresCatalogDriver) CheckClean(ctx context.Context, ledger *migrate.TableIdent) error {
	schema, err := driver.InspectSchema(ctx, "", &atlasschema.InspectOptions{Mode: atlasschema.InspectTables})
	if err != nil {
		return err
	}
	for _, table := range schema.Tables {
		if table.Name != ledger.Name {
			return &migrate.NotCleanError{Reason: fmt.Sprintf("found table %q in catalog schema", table.Name)}
		}
	}
	return nil
}

type revisionLedger struct {
	tx         *sql.Tx
	postgres   bool
	compatible map[string]bool
}

func (ledger revisionLedger) Ident() *migrate.TableIdent {
	return &migrate.TableIdent{Name: "bonnyread_atlas_revisions"}
}

func (ledger revisionLedger) ReadRevisions(ctx context.Context) ([]*migrate.Revision, error) {
	history, err := readRevisionHistory(ctx, ledger.tx)
	return atlasRevisions(history), err
}

type recordedRevision struct {
	*migrate.Revision
	expandOnly bool
}

func atlasRevisions(history []recordedRevision) []*migrate.Revision {
	revisions := make([]*migrate.Revision, 0, len(history))
	for _, record := range history {
		revisions = append(revisions, record.Revision)
	}
	return revisions
}

func readRevisionHistory(ctx context.Context, query interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}) ([]recordedRevision, error) {
	rows, err := query.QueryContext(ctx, "SELECT revision FROM bonnyread_atlas_revisions ORDER BY version")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var revisions []recordedRevision
	for rows.Next() {
		revision, err := readRecordedRevision(rows)
		if err != nil {
			return nil, err
		}
		revisions = append(revisions, revision)
	}
	return revisions, rows.Err()
}

func checkRevisionHistory(files []migrate.File, history []recordedRevision) error {
	versions := make(map[string]bool, len(files))
	for _, file := range files {
		versions[file.Version()] = true
	}
	for _, record := range history {
		if versions[record.Version] {
			continue
		}
		if len(files) == 0 || record.Version <= files[len(files)-1].Version() ||
			!record.expandOnly || record.Applied != record.Total || record.Total == 0 || record.Error != "" {
			return fmt.Errorf("database migration %s is unavailable in this build", record.Version)
		}
		// A newer suffix is safe only on top of this build's complete schema.
		for _, file := range files {
			if !slices.ContainsFunc(history, func(applied recordedRevision) bool {
				return applied.Version == file.Version() && applied.Applied == applied.Total
			}) {
				return fmt.Errorf("database migration %s precedes missing or incomplete migration %s", record.Version, file.Version())
			}
		}
	}
	return nil
}

func (ledger revisionLedger) ReadRevision(ctx context.Context, version string) (*migrate.Revision, error) {
	row := ledger.tx.QueryRowContext(ctx, Bind(ledger.postgres, "SELECT revision FROM bonnyread_atlas_revisions WHERE version = ?"), version)
	revision, err := readRevision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, migrate.ErrRevisionNotExist
	}
	return revision, err
}

func readRevision(row interface{ Scan(...any) error }) (*migrate.Revision, error) {
	record, err := readRecordedRevision(row)
	return record.Revision, err
}

func readRecordedRevision(row interface{ Scan(...any) error }) (recordedRevision, error) {
	var data []byte
	if err := row.Scan(&data); err != nil {
		return recordedRevision{}, err
	}
	decoder := gob.NewDecoder(bytes.NewReader(data))
	record := recordedRevision{Revision: &migrate.Revision{}}
	if err := decoder.Decode(record.Revision); err != nil {
		return recordedRevision{}, err
	}
	// Legacy rows end after the Atlas revision. Absence never grants compatibility.
	if err := decoder.Decode(&record.expandOnly); err != nil && !errors.Is(err, io.EOF) {
		return recordedRevision{}, err
	}
	return record, nil
}

func (ledger revisionLedger) WriteRevision(ctx context.Context, revision *migrate.Revision) error {
	var encoded bytes.Buffer
	encoder := gob.NewEncoder(&encoded)
	if err := encoder.Encode(revision); err != nil {
		return err
	}
	if err := encoder.Encode(ledger.compatible[revision.Version]); err != nil {
		return err
	}
	_, err := ledger.tx.ExecContext(ctx, Bind(ledger.postgres, "INSERT INTO bonnyread_atlas_revisions (version, revision) VALUES (?, ?) ON CONFLICT(version) DO UPDATE SET revision = excluded.revision"), revision.Version, encoded.Bytes())
	return err
}

func (ledger revisionLedger) DeleteRevision(ctx context.Context, version string) error {
	_, err := ledger.tx.ExecContext(ctx, Bind(ledger.postgres, "DELETE FROM bonnyread_atlas_revisions WHERE version = ?"), version)
	return err
}
