//go:build !windows

package libraryadoption

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

type inode struct {
	device uint64
	number uint64
}

func identity(info fs.FileInfo) inode {
	stat := info.Sys().(*syscall.Stat_t)
	return inode{uint64(stat.Dev), uint64(stat.Ino)}
}

// pathKey identifies the entry described by info, which the caller got from
// path with os.Stat (follow) or os.Lstat.
func pathKey(_ string, info fs.FileInfo, _ bool) (inode, error) { return identity(info), nil }

// rootKey identifies the directory an opened root refers to.
func rootKey(root *os.Root) (inode, error) {
	info, err := root.Stat(".")
	if err != nil {
		return inode{}, err
	}
	return identity(info), nil
}

type entryKeyer struct{}

// entryKeys identifies entries found by walking root.
func entryKeys(*os.Root) (entryKeyer, error)                     { return entryKeyer{}, nil }
func (entryKeyer) key(_ string, info fs.FileInfo) (inode, error) { return identity(info), nil }
func (entryKeyer) Close() error                                  { return nil }

// linkEntry reports a directory entry that must not be followed.
func linkEntry(entry fs.DirEntry) bool { return entry.Type()&os.ModeSymlink != 0 }

type fileStat struct{ unix.Stat_t }

func fstat(file *os.File) (fileStat, error) {
	var stat fileStat
	return stat, unix.Fstat(int(file.Fd()), &stat.Stat_t)
}

func (stat fileStat) key() inode      { return inode{uint64(stat.Dev), uint64(stat.Ino)} }
func (stat fileStat) fileKey() string { return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino) }
func (stat fileStat) size() int64     { return stat.Size }
func (stat fileStat) links() uint64   { return uint64(stat.Nlink) }

func (stat fileStat) stamp() string {
	return fmt.Sprintf("%x:%x:%d:%d:%d:%d:%d", stat.Dev, stat.Ino, stat.Size,
		stat.Mtim.Sec, stat.Mtim.Nsec, stat.Ctim.Sec, stat.Ctim.Nsec)
}

func openRegular(root *os.Root, name string, blocked map[inode]bool) (*os.File, fileStat, error) {
	var stat fileStat
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, stat, errors.New("path is not a regular file")
	}
	if blocked[identity(before)] || before.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, stat, errAlias
	}
	// A mode with no read bits is ineligible even when the process can
	// override discretionary access controls.
	if before.Mode().Perm()&0444 == 0 {
		return nil, stat, fs.ErrPermission
	}
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, stat, err
	}
	after, err := file.Stat()
	if err == nil {
		stat, err = fstat(file)
	}
	if err != nil || !os.SameFile(before, after) || stat.Nlink != 1 {
		file.Close()
		return nil, stat, errors.New("file changed during open")
	}
	return file, stat, nil
}
