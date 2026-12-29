package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

func TestMigrationPlanRiverOnlyPending(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	store, err := Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	planBefore, err := migrationPlanFor(ctx, store.State.DB)
	if err != nil {
		t.Fatal(err)
	}
	if planBefore.NeedsSnapshot {
		t.Fatalf("fresh open should not need another snapshot: %+v", planBefore)
	}
	var maxVersion int
	if err := store.State.DB.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM river_migration").Scan(&maxVersion); err != nil {
		t.Fatal(err)
	}
	if maxVersion == 0 {
		t.Fatal("expected River migrations to be recorded")
	}
	if _, err := store.State.DB.ExecContext(ctx, "DELETE FROM river_migration WHERE version = ?", maxVersion); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reader, err := storage.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	plan, err := migrationPlanFor(ctx, reader.DB)
	if err != nil {
		t.Fatal(err)
	}
	if plan.AtlasPending != 0 {
		t.Fatalf("atlas pending %d, want 0", plan.AtlasPending)
	}
	if plan.RiverPending == 0 || !plan.NeedsSnapshot {
		t.Fatalf("expected River-only pending plan, got %+v", plan)
	}
	if plan.SnapshotLabel != snapshotLabel(nil, []int{maxVersion}) {
		t.Fatalf("snapshot label %q, want river label for %d", plan.SnapshotLabel, maxVersion)
	}
}

func TestMigrationPlanAtlasPendingUsesExecutor(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	old, err := storage.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.DB.ExecContext(ctx, "CREATE TABLE bonnyread_atlas_revisions (version TEXT PRIMARY KEY NOT NULL, revision BLOB NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := storage.Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	plan, err := migrationPlanFor(ctx, reader.DB)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.NeedsSnapshot || plan.AtlasPending == 0 {
		t.Fatalf("expected atlas pending, got %+v", plan)
	}
	if plan.SnapshotLabel == "" {
		t.Fatal("missing snapshot label")
	}
}

func TestStartupPreMigrationSnapshotRiverOnly(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	store, err := Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	var maxVersion int
	if err := store.State.DB.QueryRowContext(ctx, "SELECT MAX(version) FROM river_migration").Scan(&maxVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := store.State.DB.ExecContext(ctx, "DELETE FROM river_migration WHERE version = ?", maxVersion); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, directory); err != nil {
		t.Fatal(err)
	}
	snapshots, err := filepath.Glob(filepath.Join(directory, "backups", "pre-river-*.db"))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshots) != 1 {
		t.Fatalf("expected one river pre-migration snapshot, got %v", snapshots)
	}
}
