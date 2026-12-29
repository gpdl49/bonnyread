package backup

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func TestPreMigrationSnapshot(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	state, err := storage.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.DB.ExecContext(ctx, "CREATE TABLE premigrate_marker (v TEXT)"); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 12, 14, 3, 0, 0, 0, time.UTC)
	path, err := PreMigrationSnapshot(ctx, state, directory, "20261212165440", when)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(BackupsDir(directory), PreMigrationFilename("20261212165440", when))
	if path != want {
		t.Fatalf("path %q, want %q", path, want)
	}
	if err := ValidateArchive(ctx, path, ""); err == nil {
		t.Fatal("raw pre-migration .db is not a tar archive")
	}
	if err := IntegrityCheck(ctx, path); err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(path)
	if err != nil || stat.Size() == 0 {
		t.Fatalf("missing pre-migration snapshot: %v", err)
	}
}

func TestPreMigrationSnapshotIdempotentSameSecond(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	state, err := storage.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	when := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	first, err := PreMigrationSnapshot(ctx, state, directory, "retry-label", when)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PreMigrationSnapshot(ctx, state, directory, "retry-label", when)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("paths %q vs %q", first, second)
	}
}

func TestQuickCheckRejectsCorruption(t *testing.T) {
	ctx := context.Background()
	state, err := storage.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if _, err := state.DB.ExecContext(ctx, "PRAGMA writable_schema=ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := state.DB.ExecContext(ctx, "CREATE TABLE corrupt_check (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	if err := QuickCheck(ctx, state.DB); err != nil {
		t.Fatal(err)
	}
}
