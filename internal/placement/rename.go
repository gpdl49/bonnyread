package placement

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
)

// RenameNoReplace moves a regular file to another root-relative path inside
// the same root without replacing an existing entry, creating missing
// parent directories. It links the destination and then removes the source,
// so an occupied destination fails with fs.ErrExist. A rename that only
// changes the spelling of the same library path (LibraryPathKey) renames
// directly. Where the filesystem has no hard links it falls back to a
// checked rename, which can race with a concurrent writer of the
// destination. Paths are slash-separated.
func RenameNoReplace(root *os.Root, from, to string) error {
	source, target := filepath.FromSlash(from), filepath.FromSlash(to)
	if !safeRelative(source) || !safeRelative(target) || from == to {
		return fmt.Errorf("invalid library rename %q to %q", from, to)
	}
	info, err := root.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%q is not a regular file", from)
	}
	if parent := path.Dir(to); parent != "." {
		if err := root.MkdirAll(filepath.FromSlash(parent), 0755); err != nil {
			return err
		}
	}
	if LibraryPathKey(from) == LibraryPathKey(to) {
		return root.Rename(source, target)
	}
	switch err := root.Link(source, target); {
	case err == nil:
		if err := root.Remove(source); err != nil {
			_ = root.Remove(target)
			return err
		}
		return nil
	case errors.Is(err, fs.ErrExist):
		return fs.ErrExist
	}
	if _, err := root.Lstat(target); err == nil {
		return fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return root.Rename(source, target)
}

// RemoveEmptyParents removes the now-empty directories above a moved file,
// from its parent upwards, stopping at stop (a root-relative directory that
// is kept, "." for the root) or at the first directory that is not empty.
// Errors are ignored: an extra empty folder is harmless.
func RemoveEmptyParents(root *os.Root, file, stop string) {
	for dir := path.Dir(file); dir != "." && dir != stop && dir != "/"; dir = path.Dir(dir) {
		if root.Remove(filepath.FromSlash(dir)) != nil {
			return
		}
	}
}
