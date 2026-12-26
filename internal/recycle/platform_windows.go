package recycle

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// linkUnsupported reports a hardlink the volume or share cannot make, so the
// move copies instead.
func linkUnsupported(err error) bool {
	for _, code := range []windows.Errno{windows.ERROR_NOT_SAME_DEVICE, windows.ERROR_NOT_SUPPORTED,
		windows.ERROR_ACCESS_DENIED, windows.ERROR_INVALID_FUNCTION, windows.ERROR_TOO_MANY_LINKS} {
		if errors.Is(err, code) {
			return true
		}
	}
	return false
}

// contentKey has no file ID on Windows: os.FileInfo does not carry one.
func contentKey(info os.FileInfo) string {
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}
