package store

import (
	"io/fs"
	"strings"
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"
	"github.com/riverqueue/river/riverdriver/riversqlite"
	"github.com/riverqueue/river/rivermigrate"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

// The drop migration removes naming_assignments, including a populated table,
// from the previous schema. Naming schemes survive the upgrade and are no longer
// referenced by the dropped rows.
func TestDropNamingAssignmentsMigrationFromPreviousSchema(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	previous := &migrate.MemDir{}
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	const base = "20261216080000_library_scan.sql"
	for _, file := range entries {
		if name := file.Name(); strings.HasSuffix(name, ".sql") && name <= base {
			data, err := migrationFiles.ReadFile("migrations/" + name)
			if err != nil {
				t.Fatal(err)
			}
			if err := previous.WriteFile(name, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	sum, err := previous.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(previous, sum); err != nil {
		t.Fatal(err)
	}
	old, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if old != nil {
			_ = old.Close()
		}
	}()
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
	executor, err := migrate.NewExecutor(driver, previous, revisionLedger{tx: tx})
	if err != nil {
		t.Fatal(err)
	}
	if err := executor.ExecuteN(ctx, 0); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO naming_schemes (id, kind, name, templates, options, created_at, updated_at)
		    VALUES ('ns_kept', 'movie', 'Kept', '{"containerFolder":"Kept","file":"{Movie Title}"}',
		    '{"rename":true,"colonMode":"smart","illegalMode":"replace"}', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		`INSERT INTO naming_assignments (scope, scope_ref, scheme_id, updated_at) VALUES ('root_folder', 'library', 'ns_kept', CURRENT_TIMESTAMP)`,
	} {
		if _, err := tx.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	river, err := rivermigrate.New(riversqlite.New(old.DB), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := river.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	old = nil

	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var tables int
	if err := upgraded.State.DB.QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE name = 'naming_assignments' OR tbl_name = 'naming_assignments'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("naming_assignments objects after upgrade = %d, %v", tables, err)
	}
	scheme, err := upgraded.Catalog.NamingScheme.Get(ctx, "ns_kept")
	if err != nil || scheme.Name != "Kept" {
		t.Fatalf("naming scheme after upgrade = %v, %v", scheme, err)
	}
	if err := upgraded.Catalog.NamingScheme.DeleteOneID("ns_kept").Exec(ctx); err != nil {
		t.Fatalf("unreferenced scheme could not be deleted: %v", err)
	}
}
