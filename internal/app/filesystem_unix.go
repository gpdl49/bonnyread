//go:build !windows

package app

import (
	"errors"
	"math"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

func checkRootWritable(path string) error {
	return unix.Access(filepath.Clean(path), unix.W_OK)
}

func availableDirectoryBytes(dir *os.Root) (*int64, error) {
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
