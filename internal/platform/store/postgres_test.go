package store_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestPostgresCatalog(t *testing.T) {
	ctx := t.Context()
	config := store.PostgreSQL(storetest.PostgresDSN(t))
	db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	other, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	if !db.IsPostgres() || !store.IsPostgresDB(db.State.DB) {
		t.Fatal("PostgreSQL backend was not selected")
	}
	if err := db.State.Backup(ctx, "unused"); !errors.Is(err, store.ErrExternalBackup) {
		t.Fatalf("physical backup error = %v", err)
	}
	if err := db.Transact(ctx, func(tx *store.Tx) error {
		return tx.Publish(ctx, "test", "synthetic", map[string]string{"dialect": "postgres"})
	}); err != nil {
		t.Fatal(err)
	}
	row, err := other.Catalog.Event.Query().Only(ctx)
	if err != nil || row.Topic != "test" {
		t.Fatalf("read committed event from second store: %v, %v", row, err)
	}
	if n, err := db.Catalog.QualityProfile.Query().Count(ctx); err != nil || n != 1 {
		t.Fatalf("default quality profile count = %d, err = %v", n, err)
	}
}

func TestDatabaseConfigHidesCredentials(t *testing.T) {
	const password = "synthetic-secret-marker"
	dsn := "postgres://fixture:" + password + "@127.0.0.1:1/fixture?sslmode=disable"
	cfg, err := store.ParseDatabaseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg), password) {
		t.Fatal("database configuration exposed its DSN")
	}
	_, err = store.ParseDatabaseConfig(dsn + "&connect_timeout=invalid")
	if err == nil || strings.Contains(err.Error(), password) {
		t.Fatal("expected a credential-free malformed DSN error")
	}
}
