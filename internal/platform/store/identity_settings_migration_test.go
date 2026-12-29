package store

import (
	"testing"

	"ariga.io/atlas/sql/migrate"
	atlassqlite "ariga.io/atlas/sql/sqlite"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// The identity_settings migration adds an empty table to the previous
// schema; a missing row means the online breached-password check is off.
func TestIdentitySettingsMigrationFromPreviousSchema(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	state, err := storage.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	current, err := embeddedMigrationDir()
	if err != nil {
		t.Fatal(err)
	}
	files, err := current.Files()
	if err != nil {
		t.Fatal(err)
	}
	previous := &migrate.MemDir{}
	for _, file := range files {
		if file.Version() <= "20261216093000" {
			if err := previous.WriteFile(file.Name(), file.Bytes()); err != nil {
				t.Fatal(err)
			}
		}
	}
	checksum, err := previous.Checksum()
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.WriteSumFile(previous, checksum); err != nil {
		t.Fatal(err)
	}
	tx, err := state.DB.BeginTx(ctx, nil)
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO evaluation_settings (id, minimum_free_bytes) VALUES ('movie', 42)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if _, err := upgraded.Catalog.IdentitySettings.Get(ctx, "identity"); !ent.IsNotFound(err) {
		t.Fatalf("identity settings after upgrade: %v", err)
	}
	row, err := upgraded.Catalog.IdentitySettings.Create().SetID("identity").Save(ctx)
	if err != nil || row.BreachedPasswordOnline || row.Version != 1 {
		t.Fatalf("default identity settings = %+v, %v", row, err)
	}
	if gates, err := upgraded.Catalog.EvaluationSettings.Get(ctx, "movie"); err != nil || gates.MinimumFreeBytes != 42 {
		t.Fatalf("existing settings changed: %+v, %v", gates, err)
	}
}
