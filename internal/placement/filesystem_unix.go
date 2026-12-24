//go:build !windows

package placement

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func checkPlacementWrites() error { return nil }

func openRegularFile(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
}

func syncDirectory(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// stageHardlink pins both directories. A successful link gives the caller
// exclusive ownership of the stage name, including during verification.
func stageHardlink(source, target *os.Root, name, stage string) (bool, error) {
	from, err := source.Open(".")
	if err != nil {
		return false, err
	}
	defer from.Close()
	to, err := target.Open(".")
	if err != nil {
		return false, err
	}
	defer to.Close()
	err = unix.Linkat(int(from.Fd()), name, int(to.Fd()), stage, 0)
	if errors.Is(err, unix.EXDEV) || errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EPERM) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Use change time as well as size and modification time so replay detects a
// write between verification and publication even if the mtime was restored.
func packChangeTime(file *os.File) (time.Time, error) {
	var stat unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &stat)
	return time.Unix(stat.Ctim.Unix()), err
}
