//go:build !windows

package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func checkStatePath(string) error { return nil }

func databaseURLPath(path string) string { return path }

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
