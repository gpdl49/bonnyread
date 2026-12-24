package storage

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestSQLiteConformanceWriterLockAndBusy(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	state, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if state != nil {
			if err := state.Close(); err != nil {
				t.Error(err)
			}
		}
	})
	if lock, err := LockStateDir(dir); !errors.Is(err, ErrWriterActive) {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("offline lock while service owns the directory: %v", err)
	}
	if _, err := state.DB.ExecContext(ctx, "CREATE TABLE fixture (value TEXT)"); err != nil {
		t.Fatal(err)
	}

	var timeout int
	if err := state.DB.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != 5000 {
		t.Fatalf("writer busy_timeout = %d ms, err=%v", timeout, err)
	}

	// A separate SQLite connection deliberately bypasses the state-directory lock.
	// Its reads can still proceed in WAL mode, while BEGIN IMMEDIATE waits.
	other, err := sql.Open("sqlite", databaseURL(filepath.Join(dir, DatabaseName)))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.SetMaxOpenConns(1)
	if _, err := other.ExecContext(ctx, "PRAGMA busy_timeout=100"); err != nil {
		t.Fatal(err)
	}
	tx, err := state.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	start := time.Now()
	contender, err := other.BeginTx(ctx, nil)
	if contender != nil {
		contender.Rollback()
	}
	var busy *sqlite.Error
	if !errors.As(err, &busy) || busy.Code() != sqlite3.SQLITE_BUSY || time.Since(start) < 50*time.Millisecond {
		t.Fatalf("competing writer wanted SQLITE_BUSY after waiting, got %v after %v", err, time.Since(start))
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO fixture VALUES ('writer')"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := other.QueryRowContext(ctx, "SELECT count(*) FROM fixture").Scan(&count); err != nil || count != 0 {
		t.Fatalf("reader saw uncommitted rows: count=%d err=%v", count, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := other.ExecContext(ctx, "INSERT INTO fixture VALUES ('contender')"); err != nil {
		t.Fatalf("write after SQLite transaction released while the state-directory lock is still held: %v", err)
	}

	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	state = nil
	lock, err := LockStateDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if reopened, err := Open(ctx, dir); !errors.Is(err, ErrWriterActive) {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatalf("service startup while offline lock is held: %v", err)
	}
}
