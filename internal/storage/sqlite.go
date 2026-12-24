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
	return errors.Join(err, state.lock.Close())
}
