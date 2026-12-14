package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/gpdl49/bonnyread/internal/storage"
)

// writerLockName must match the lock file storage.Open takes, so restore
// staging and the startup swap exclude a running service and each other.
const writerLockName = ".writer.lock"

// lockStateDir takes the state-directory writer lock without opening the
// database. It returns storage.ErrWriterActive when another process holds it.
func lockStateDir(directory string) (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(directory, writerLockName), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open state lock: %w", err)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, storage.ErrWriterActive
		}
		return nil, fmt.Errorf("lock state directory: %w", err)
	}
	return lock, nil
}
