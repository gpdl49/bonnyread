package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/backup"
	"github.com/gpdl49/bonnyread/internal/store"
)

func TestDatabaseExportImportCommand(t *testing.T) {
	ctx := context.Background()
	source, target, directory := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("BONNYREAD_STATE_DIR", source)
	t.Setenv("BONNYREAD_ADOPTION_ROOTS", "")
	t.Setenv("BONNYREAD_BACKUP_PASSPHRASE_FILE", "")
	catalog, err := store.Open(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	if err := catalog.Catalog.Movie.Create().SetMetadataID("local-test:7").SetTitle("Local fixture").SetYear(2026).SetSlot("1080p").Exec(ctx); err != nil {
		catalog.Close()
		t.Fatal(err)
	}
	if err := catalog.Close(); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"db", "export", "--directory", directory, "--sanitised"}); err != nil {
		t.Fatal(err)
	}
	archives, err := filepath.Glob(filepath.Join(directory, "export-sanitised-reenter-secrets-*.tar.zst"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("expected a labelled archive, got %v (%v)", archives, err)
	}
	t.Setenv("BONNYREAD_STATE_DIR", target)
	if err := run(ctx, []string{"db", "import", "--archive", archives[0], "--confirm-sanitised"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(target, "bonnyread.sqlite3")); !os.IsNotExist(err) {
		t.Fatalf("import opened the live database before startup (%v)", err)
	}
	if _, err := backup.ApplyPendingRestore(ctx, target, time.Now()); err != nil {
		t.Fatal(err)
	}
	restored, err := store.Open(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	movie, err := restored.Catalog.Movie.Query().Only(ctx)
	if err != nil || movie.Title != "Local fixture" {
		t.Fatalf("imported movie = %+v (%v)", movie, err)
	}
}
