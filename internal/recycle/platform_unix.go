//go:build !windows

package recycle

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// linkUnsupported reports a hardlink the filesystem cannot make, so the move
// copies instead.
func linkUnsupported(err error) bool {
	for _, errno := range []syscall.Errno{syscall.EXDEV, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.EPERM, syscall.EMLINK} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

func contentKey(info os.FileInfo) string {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%x:%x:%d:%d", stat.Dev, stat.Ino, info.Size(), info.ModTime().UnixNano())
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}
