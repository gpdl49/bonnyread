//go:build !windows

package placement

import (
	"errors"

	"golang.org/x/sys/unix"
)

// cloneUnsupported reports a clone that the filesystem or the pair of
// directories cannot make (IMP-049): another filesystem, no clone support,
// or a refusal. EINVAL, ENOTTY and ENOSYS are how several filesystems and
// kernels report a missing clone operation.
func cloneUnsupported(err error) bool {
	for _, errno := range []unix.Errno{unix.EXDEV, unix.ENOTSUP, unix.EOPNOTSUPP, unix.EPERM, unix.EINVAL, unix.ENOTTY, unix.ENOSYS} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}
