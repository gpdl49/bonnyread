package storage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Runs natively on every OS, including the Windows storage workflow.
func TestBackupPublishesDurablyWithoutReplacing(t *testing.T) {
	state, err := Open(t.Context(), filepath.Join(t.TempDir(), "state # 100%"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if _, err := state.DB.ExecContext(t.Context(), "CREATE TABLE fixture (id INTEGER); INSERT INTO fixture VALUES (7)"); err != nil {
		t.Fatal(err)
	}
	backups := t.TempDir()
	destination := filepath.Join(backups, "pre-1-20261226T000000Z.db")
	if err := state.Backup(t.Context(), destination); err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if err := state.Backup(t.Context(), destination); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second Backup to the same name: %v, want os.ErrExist", err)
	}
	entries, err := os.ReadDir(backups)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(destination) {
		t.Fatalf("backup directory holds %v, want only the published snapshot", entries)
	}

	// The snapshot is a complete database.
	copyDir := t.TempDir()
	raw, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copyDir, DatabaseName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(t.Context(), copyDir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var id int
	if err := restored.DB.QueryRowContext(t.Context(), "SELECT id FROM fixture").Scan(&id); err != nil || id != 7 {
		t.Fatalf("snapshot row = %d, %v", id, err)
	}
}

func TestPublishAndSyncDir(t *testing.T) {
	dir := t.TempDir()
	staging := filepath.Join(dir, ".staging")
	if err := os.WriteFile(staging, []byte("first"), 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(dir, "published")
	if err := Publish(staging, destination); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	// On Unix the staging name is still a link to the published file.
	_ = os.Remove(staging)
	if err := os.WriteFile(staging, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Publish(staging, destination)
	if !errors.Is(err, os.ErrExist) {
		t.Fatalf("Publish over an existing file: %v, want os.ErrExist", err)
	}
	if got, _ := os.ReadFile(destination); string(got) != "first" {
		t.Fatalf("published file was replaced: %q", got)
	}
	if err := SyncDir(dir); err != nil {
		t.Fatalf("SyncDir: %v", err)
	}
	if err := SyncDir(filepath.Join(dir, "missing")); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("SyncDir on a missing directory: %v", err)
	}
}
