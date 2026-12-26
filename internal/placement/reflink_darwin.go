package placement

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneFile reflinks the named source into a new stage with clonefileat,
// between the pinned directory handles. clonefileat never replaces an
// existing name. The caller verifies the clone's content against the journal,
// which also detects a source replaced after it was opened.
func cloneFile(source *os.Root, _ *os.File, name string, target *os.Root, stage string) (bool, error) {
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
	err = unix.Clonefileat(int(from.Fd()), name, int(to.Fd()), stage, unix.CLONE_NOFOLLOW)
	switch {
	case err == nil:
		return true, nil
	case cloneUnsupported(err):
		return false, nil
	case errors.Is(err, unix.EEXIST):
		return false, &os.LinkError{Op: "clonefileat", Old: name, New: stage, Err: os.ErrExist}
	default:
		return false, err
	}
}
