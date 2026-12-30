package store

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// BONNYREAD_MIGRATE=off never migrates and refuses a database that lacks this binary's
// migrations; once another process migrates, it opens (DEP-053, DEP-092).
func TestMigrationsOff(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			ctx := t.Context()
			config := DatabaseConfig{}
			if engine == "postgres" {
				config = PostgreSQL(storetest.PostgresDSN(t))
			}
			dir := t.TempDir()
			off := config.WithoutMigrations()
			if !off.MigrationsOff() || config.MigrationsOff() {
				t.Fatal("WithoutMigrations must not change the receiver")
			}
			reason, err := off.PendingMigrations(ctx, dir)
			if err != nil || reason == "" {
				t.Fatalf("fresh database: reason %q, %v", reason, err)
			}
			if db, err := OpenConfigured(ctx, dir, off, BackupOptions{}); !errors.Is(err, ErrMigrationsPending) {
				if db != nil {
					db.Close()
				}
				t.Fatalf("BONNYREAD_MIGRATE=off opened an unmigrated database: %v", err)
			}
			// The fresh database is still unmigrated.
			if reason, err := off.PendingMigrations(ctx, dir); err != nil || reason == "" {
				t.Fatalf("BONNYREAD_MIGRATE=off migrated: %q, %v", reason, err)
			}

			migrated, err := OpenConfigured(ctx, dir, config, BackupOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := migrated.Close(); err != nil {
				t.Fatal(err)
			}
			if reason, err := off.PendingMigrations(ctx, dir); err != nil || reason != "" {
				t.Fatalf("migrated database: %q, %v", reason, err)
			}
			db, err := OpenConfigured(ctx, dir, off, BackupOptions{})
			if err != nil {
				t.Fatalf("BONNYREAD_MIGRATE=off on a migrated database: %v", err)
			}
			db.Close()
		})
	}
}

// BONNYREAD_DB_LISTEN_DSN gives LISTEN sessions their own pool (DEP-018).
func TestListenDSN(t *testing.T) {
	if _, err := (DatabaseConfig{}).WithListenDSN("postgres://localhost/x"); err == nil {
		t.Fatal("accepted BONNYREAD_DB_LISTEN_DSN with SQLite")
	}
	dsn := storetest.PostgresDSN(t)
	config := PostgreSQL(dsn)
	if _, err := config.WithListenDSN("mysql://x"); err == nil {
		t.Fatal("accepted a non-PostgreSQL BONNYREAD_DB_LISTEN_DSN")
	}
	config, err := config.WithListenDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db, err := OpenConfigured(t.Context(), t.TempDir(), config, BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if db.listenPool() == db.postgres || db.listenPool() == nil {
		t.Fatal("LISTEN sessions do not use the BONNYREAD_DB_LISTEN_DSN pool")
	}
	if err := db.listenPool().Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
}
