//go:build !windows

package libraryscan

import (
	"fmt"
	"io/fs"
	"syscall"
)

func fileKey(info fs.FileInfo) string {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%x:%x", stat.Dev, stat.Ino)
	}
	return ""
}
