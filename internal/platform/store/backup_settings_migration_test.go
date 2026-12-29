package store

import (
	"database/sql"
	"strings"
	"testing"

	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// The backup_settings migration adds an empty table to the previous schema; a
// missing row means external backups are unconfirmed.
func TestBackupSettingsMigrationFromPreviousSchema(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, cfg DatabaseConfig) {
		ctx, stateDir := t.Context(), t.TempDir()
		var db *sql.DB
		var closeOld func()
		engine := dialect.SQLite
		if cfg.IsPostgres() {
			engine = dialect.Postgres
			conn, closeDB, err := cfg.OpenPostgresDB(ctx)
			if err != nil {
				t.Fatal(err)
			}
			db, closeOld = conn, closeDB
		} else {
			state, err := storage.Open(ctx, stateDir)
			if err != nil {
				t.Fatal(err)
			}
			db, closeOld = state.DB, func() { _ = state.Close() }
		}
		dir, err := catalogMigrationDir(engine)
		if err != nil {
			t.Fatal(err)
		}
		files, err := dir.Files()
		if err != nil {
			t.Fatal(err)
		}
		var previous string
		for i, file := range files {
			if i > 0 && strings.HasSuffix(file.Name(), "_backup_settings.sql") {
				previous = files[i-1].Version()
				if err := LintCatalogMigration(file.Name(), file.Bytes(), false); err != nil {
					t.Fatal(err)
				}
			}
		}
		if previous == "" {
			t.Fatal("missing backup settings migration or predecessor")
		}
		if err := migrateCatalogDialect(ctx, db, engine, previous); err != nil {
			t.Fatal(err)
		}
		if err := migrateTestRiver(ctx, db, cfg.IsPostgres()); err != nil {
			t.Fatal(err)
		}
		closeOld()
		upgraded, err := OpenConfigured(ctx, stateDir, cfg, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		if _, err := upgraded.Catalog.BackupSettings.Get(ctx, "backup"); !ent.IsNotFound(err) {
			t.Fatalf("backup settings after upgrade: %v", err)
		}
		row, err := upgraded.Catalog.BackupSettings.Create().SetID("backup").Save(ctx)
		if err != nil || row.ExternalBackupAcknowledgedAt != nil || row.Version != 1 {
			t.Fatalf("default backup settings = %+v, %v", row, err)
		}
	})
}
