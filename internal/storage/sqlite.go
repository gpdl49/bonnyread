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

	"golang.org/x/sys/unix"
	"modernc.org/sqlite"

	"github.com/gpdl49/bonnyread/internal/telemetry"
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

// LockStateDir takes the exclusive writer lock on an existing state directory
// without opening the database. Close the returned file to release the lock.
// It returns ErrWriterActive immediately when the lock is already held.
func LockStateDir(directory string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(directory, ".writer.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open state lock: %w", err)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrWriterActive
		}
		return nil, fmt.Errorf("lock state directory: %w", err)
	}
	return lock, nil
}

func databaseURL(path string) string {
	query := url.Values{
		"_pragma": {"busy_timeout(5000)", "foreign_keys(1)", "journal_mode(WAL)", "synchronous(FULL)"},
		"_txlock": {"immediate"},
	}
	return (&url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}).String()
}

func (state *SQLite) Close() error {
	var err error
	if state.DB != nil {
		err = state.DB.Close()
	}
	return errors.Join(err, state.lock.Close())
}

// Backup writes a consistent database to a new file using SQLite's live
// snapshot facility. The source may be in WAL mode with uncheckpointed writes.
func (state *SQLite) Backup(ctx context.Context, destination string) error {
	destination, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	// Write to an empty private file, then publish the finished snapshot with
	// a same-directory link. An existing backup is never replaced.
	directory := filepath.Dir(destination)
	file, err := os.CreateTemp(directory, ".bonnyread-backup-*")
	if err != nil {
		return fmt.Errorf("stage SQLite backup: %w", err)
	}
	defer file.Close()
	defer os.Remove(file.Name())

	if _, err := state.DB.ExecContext(ctx, "VACUUM INTO ?", file.Name()); err != nil {
		return fmt.Errorf("create SQLite backup: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync SQLite backup: %w", err)
	}
	if err := os.Link(file.Name(), destination); err != nil {
		return fmt.Errorf("publish SQLite backup: %w", err)
	}
	parent, err := os.Open(directory)
	if err != nil {
		return fmt.Errorf("open backup directory: %w", err)
	}
	defer parent.Close()
	if err := parent.Sync(); err != nil {
		return fmt.Errorf("sync backup directory: %w", err)
	}
	return nil
}
