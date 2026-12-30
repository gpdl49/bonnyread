//go:build !windows

package placement

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"syscall"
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

func CanonicalLibraryPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Dir(path) != path
}

// RealDirectoryPath is a Windows check for reparse points that
// filepath.EvalSymlinks does not resolve. On Unix, EvalSymlinks covers it.
func RealDirectoryPath(string) error { return nil }

// DirectoryWritable reports whether the process may write to the directory.
func DirectoryWritable(path string) error {
	return unix.Access(filepath.Clean(path), unix.W_OK)
}

// AvailableBytes reports the space available to this account on the
// filesystem of an opened directory.
func AvailableBytes(dir *os.Root) (*int64, error) {
	file, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &stat); err != nil {
		return nil, err
	}
	if stat.Bsize <= 0 {
		return nil, errors.New("filesystem reported invalid block size")
	}
	blocks, blockSize := uint64(stat.Bavail), uint64(stat.Bsize)
	free := int64(min(blocks, math.MaxInt64/blockSize) * blockSize)
	return &free, nil
}

// fileKey is device:inode in hex, as libraryscan records it.
func fileKey(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino)
}

func tryMutationLock(file *os.File) (acquired, supported bool, err error) {
	err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	switch {
	case err == nil:
		return true, true, nil
	case errors.Is(err, unix.EWOULDBLOCK), errors.Is(err, unix.EINTR):
		return false, true, nil
	case errors.Is(err, unix.ENOTSUP), errors.Is(err, unix.ENOSYS), errors.Is(err, unix.ENOLCK), errors.Is(err, unix.EBADF), errors.Is(err, unix.EOPNOTSUPP):
		return false, false, nil
	default:
		return false, true, err
	}
}

func handleFileKey(file *os.File) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	return fileKey(info), nil
}
