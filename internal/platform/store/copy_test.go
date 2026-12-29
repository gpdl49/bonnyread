package store

import (
	"database/sql"
	"path/filepath"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestCopyUpgradesAnOlderSQLiteSnapshot(t *testing.T) {
	ctx := t.Context()
	target := PostgreSQL(storetest.PostgresDSN(t))
	if err := target.MigratePostgres(ctx); err != nil {
		t.Fatal(err)
	}
	origin, err := embeddedMigrationDir()
	if err != nil {
		t.Fatal(err)
	}
	files, err := origin.Files()
	if err != nil {
		t.Fatal(err)
	}
	initial := files[0]
	history := &migrate.MemDir{}
	if err := history.WriteFile(initial.Name(), initial.Bytes()); err != nil {
		t.Fatal(err)
	}
	checksum, err := history.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(history, checksum); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.Close() })
	tx, err := old.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "CREATE TABLE bonnyread_atlas_revisions (version TEXT PRIMARY KEY NOT NULL, revision BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	driver, err := atlassqlite.Open(tx)
	if err != nil {
		t.Fatal(err)
	}
	executor, err := migrate.NewExecutor(driver, history, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO movies (id, metadata_id, title, year, slot)
		VALUES (9, 'legacy:9', 'Legacy movie', 2026, '1080p')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// The legacy movie drop needs a root and a profile to place the movie.
	bootstrapLegacyMovieRoot(t, old.DB, false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, storage.DatabaseName)
	counts, err := CopySQLiteToPostgres(ctx, path, target)
	if err != nil || counts["items"] != 1 || counts["quality_profiles"] != 1 {
		t.Fatalf("copy from original schema: %v, %v", counts, err)
	}
	readOriginal, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer readOriginal.Close()
	version, err := backup.CurrentSchemaVersion(ctx, readOriginal)
	// The source keeps the version it had: that of the build before the drop.
	if err != nil || version != legacyDropPredecessor(t, dialect.SQLite) {
		t.Fatalf("source schema changed: %s (%v)", version, err)
	}
}
