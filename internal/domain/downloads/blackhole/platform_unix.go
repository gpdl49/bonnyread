//go:build darwin || linux

package blackhole

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const platformSupported = true

func fileID(info fs.FileInfo) (FileID, error) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Ino == 0 {
		return FileID{}, errors.New("filesystem identity unavailable")
	}
	return FileID{Device: uint64(stat.Dev), Inode: uint64(stat.Ino)}, nil
}

func linkAt(source *os.File, stage string, target *os.File, ref string) error {
	return unix.Linkat(int(source.Fd()), stage, int(target.Fd()), ref, 0)
}
