//go:build !windows

package health

import (
	"path/filepath"

	"golang.org/x/sys/unix"
)

func sameDevice(left, right string) (bool, error) {
	if !filepath.IsAbs(left) || !filepath.IsAbs(right) {
		return false, errRelativePath
	}
	var a, b unix.Stat_t
	if err := unix.Stat(left, &a); err != nil {
		return false, err
	}
	if err := unix.Stat(right, &b); err != nil {
		return false, err
	}
	return a.Dev == b.Dev, nil
}

func checkDirectoryAccess(path string, writable bool) error {
	mode := uint32(unix.R_OK | unix.X_OK)
	if writable {
		mode |= unix.W_OK
	}
	return unix.Access(path, mode)
}

// FreeBytes returns the bytes available to unprivileged users at path.
func FreeBytes(path string) (uint64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), nil
}
