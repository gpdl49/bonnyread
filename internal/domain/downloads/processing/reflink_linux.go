//go:build linux

package processing

import (
	"os"

	"golang.org/x/sys/unix"
)

// reflink clones src into dst with FICLONE; it fails where the filesystem
// cannot share extents.
func reflink(dst, src *os.File) error {
	return unix.IoctlFileClone(int(dst.Fd()), int(src.Fd()))
}
