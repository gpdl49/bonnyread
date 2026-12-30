// Package storage manages the first-live local SQLite writer and backup boundary.
package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"modernc.org/sqlite"

	"github.com/gpdl49/bonnyread/internal/platform/telemetry"
)

const DatabaseName = "bonnyread.sqlite3"

// ErrWriterActive means the state directory is locked by a running Bonnyread.
var ErrWriterActive = errors.New("Bonnyread already owns the state directory")

type SQLite struct {
	DB   *sql.DB
	lock *os.File
}

func Open(ctx context.Context, directory string) (*SQLite, error) {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	if err := checkStatePath(directory); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(directory, 0750); err != nil {
		return nil, fmt.Errorf("create state directory: %w", err)
	}
	lock, err := LockStateDir(directory)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(directory, DatabaseName)
	state := &SQLite{lock: lock}
	dsn := databaseURL(path)
	if telemetry.Enabled() {
		var connector driver.Connector
		connector, err = sqlite.NewConnector(dsn)
		if err == nil {
			state.DB = sql.OpenDB(telemetry.SQLiteConnector(connector))
		}
	} else {
		state.DB, err = sql.Open("sqlite", dsn)
	}
	if err != nil {
		_ = state.Close()
		return nil, fmt.Errorf("open SQLite: %w", err)
	}
	state.DB.SetMaxOpenConns(1)
	if err := state.DB.PingContext(ctx); err != nil {
		_ = state.Close()
		return nil, fmt.Errorf("start SQLite: %w", err)
	}
	return state, nil
}

func databaseURL(path string) string {
	query := url.Values{
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)", "synchronous(FULL)"},
		"_txlock": {"immediate"},
	}
	return (&url.URL{Scheme: "file", Path: databaseURLPath(path), RawQuery: query.Encode()}).String()
}

func (state *SQLite) Close() error {
	var err error
	if state.DB != nil {
		err = state.DB.Close()
	}
	return errors.Join(err, UnlockStateDir(state.lock))
}

// Backup writes a consistent database to a new file using SQLite's live
// snapshot facility. The source may be in WAL mode with uncheckpointed writes.
// The snapshot is written to an empty private file in the destination
// directory and published only when complete; an existing backup is never
// replaced (os.ErrExist).
func (state *SQLite) Backup(ctx context.Context, destination string) error {
	destination, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(destination), ".bonnyread-backup-*")
	if err != nil {
		return fmt.Errorf("stage SQLite backup: %w", err)
	}
	staging := file.Name()
	// Windows cannot remove or rename a file this process still has open.
	defer os.Remove(staging)
	if err := file.Close(); err != nil {
		return fmt.Errorf("stage SQLite backup: %w", err)
	}
	if _, err := state.DB.ExecContext(ctx, "VACUUM INTO ?", staging); err != nil {
		return fmt.Errorf("create SQLite backup: %w", err)
	}
	if err := syncFile(staging); err != nil {
		return fmt.Errorf("sync SQLite backup: %w", err)
	}
	if err := Publish(staging, destination); err != nil {
		return fmt.Errorf("publish SQLite backup: %w", err)
	}
	return nil
}

func syncFile(path string) error {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
