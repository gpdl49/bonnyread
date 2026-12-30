//go:build !windows

package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func checkStatePath(string) error { return nil }

func databaseURLPath(path string) string { return path }

// LockStateDir takes the exclusive writer lock on an existing state directory
// without opening the database. UnlockStateDir releases it.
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

// UnlockStateDir releases the lock before closing its file. A program started
// at this moment inherits the open file until it execs, and closing alone
// would leave the directory locked until then.
func UnlockStateDir(lock *os.File) error {
	return errors.Join(unix.Flock(int(lock.Fd()), unix.LOCK_UN), lock.Close())
}
