//go:build !windows

package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestSQLiteWriterLockAndRestore(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	state, err := Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()

	duplicate, err := Open(ctx, directory)
	if !errors.Is(err, ErrWriterActive) {
		if duplicate != nil {
			duplicate.Close()
		}
		t.Fatalf("second writer returned %v", err)
	}
	if _, err := state.DB.ExecContext(ctx, "CREATE TABLE fixture (name TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := state.DB.ExecContext(ctx, "INSERT INTO fixture VALUES ('lantern harbor')"); err != nil {
		t.Fatal(err)
	}
	backupDir := t.TempDir()
	backup := filepath.Join(backupDir, DatabaseName)
	if err := state.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if err := state.Backup(ctx, backup); !errors.Is(err, os.ErrExist) {
		t.Fatalf("backup overwrote existing path: %v", err)
	}
	if _, err := state.DB.ExecContext(ctx, "INSERT INTO fixture VALUES ('after backup')"); err != nil {
		t.Fatal(err)
	}
	restored, err := Open(ctx, backupDir)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()

	assertSnapshot := func(state *SQLite, want int) {
		t.Helper()
		var count int
		if err := state.DB.QueryRowContext(ctx, "SELECT count(*) FROM fixture").Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Fatalf("restored %d rows, want %d", count, want)
		}
	}
	assertSnapshot(restored, 1)
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, directory)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	assertSnapshot(reopened, 2)
}

// A program started while the state closes briefly inherits the lock's file.
func TestSQLiteCloseUnlocksInheritedFile(t *testing.T) {
	directory := t.TempDir()
	state, err := Open(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	inherited, err := unix.Dup(int(state.lock.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(inherited)
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), directory)
	if err != nil {
		t.Fatalf("reopen while the old file is still inherited: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}
