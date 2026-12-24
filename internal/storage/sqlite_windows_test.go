package storage

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsStateDirLockAcrossProcesses(t *testing.T) {
	const fixtureEnv = "BONNYREAD_TEST_WINDOWS_STATE_LOCK_DIR"
	if directory := os.Getenv(fixtureEnv); directory != "" {
		lock, err := LockStateDir(directory)
		if lock != nil {
			lock.Close()
		}
		if !errors.Is(err, ErrWriterActive) {
			t.Fatalf("other process's state lock: %v", err)
		}
		return
	}
	directory := t.TempDir()
	lock, err := LockStateDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		lock.Close()
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestWindowsStateDirLockAcrossProcesses$")
	child.Env = append(os.Environ(), fixtureEnv+"="+directory)
	output, err := child.CombinedOutput()
	closeErr := lock.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("lock held across processes: %v, close: %v\n%s", err, closeErr, output)
	}
	reopened, err := LockStateDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
}

func TestWindowsSQLiteUsesStatePathAndGatesBackup(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "state # 100%")
	state, err := Open(t.Context(), directory)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if _, err := state.DB.ExecContext(t.Context(), "CREATE TABLE fixture (id INTEGER)"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, DatabaseName)); err != nil {
		t.Fatalf("database was not created at the configured path: %v", err)
	}

	backupDir := t.TempDir()
	destination := filepath.Join(backupDir, DatabaseName)
	if err := state.Backup(t.Context(), destination); !errors.Is(err, errDurableBackupUnsupported) {
		t.Fatalf("Backup: %v", err)
	}
	if entries, err := os.ReadDir(backupDir); err != nil || len(entries) != 0 {
		t.Fatalf("backup directory changed: %v, %v", entries, err)
	}
}

func TestWindowsSQLiteRejectsUNCPaths(t *testing.T) {
	// Reject the syntax before trying to access the share.
	if err := checkStatePath(`\\fixture.invalid\state`); err == nil {
		t.Fatal("accepted a UNC state directory")
	}
}
