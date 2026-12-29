package placement

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/google/uuid"
)

const RootMarker = ".bonnyread-root"

var ErrRootMarkerMismatch = errors.New("library root marker does not match")
var ErrRootMarkerMissing = errors.New("library root marker is missing")

// OpenLibrary opens a canonical root without following a configured symlink.
func OpenLibrary(path string) (*os.Root, error) {
	canonical, err := canonicalDirectory(path)
	if err != nil {
		return nil, err
	}
	if canonical != path {
		return nil, errors.New("library root is not a canonical directory")
	}
	if err := RealDirectoryPath(path); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	current, currentErr := os.Lstat(path)
	if err != nil || currentErr != nil || !os.SameFile(info, current) {
		root.Close()
		return nil, errors.New("library root changed during open")
	}
	return root, nil
}

// SyncDirectory makes the directory entries of root durable, for example
// after a rename.
func SyncDirectory(root *os.Root) error { return syncDirectory(root) }

// CreateMarker exclusively creates and syncs the marker. The caller holds the
// same rooted handle through catalog commit and can remove its own marker on
// rollback.
func CreateMarker(root *os.Root, marker uuid.UUID) error {
	if err := checkPlacementWrites(); err != nil {
		return err
	}
	file, err := root.OpenFile(RootMarker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, writeErr := io.WriteString(file, marker.String()+"\n")
	err = errors.Join(writeErr, file.Sync(), file.Close(), syncDirectory(root))
	if err != nil {
		return errors.Join(err, root.Remove(RootMarker))
	}
	return nil
}

func ReadMarker(root *os.Root) (uuid.UUID, error) {
	file, err := openRegular(root, RootMarker)
	if errors.Is(err, fs.ErrNotExist) {
		return uuid.Nil, ErrRootMarkerMissing
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("%w: %w", ErrRootMarkerMismatch, err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 38))
	if err != nil {
		return uuid.Nil, err
	}
	if len(data) == 37 && data[36] == '\n' {
		data = data[:36]
	}
	marker, err := uuid.Parse(string(data))
	if err != nil || string(data) != marker.String() || marker == uuid.Nil {
		return uuid.Nil, ErrRootMarkerMismatch
	}
	return marker, nil
}

func VerifyMarker(root *os.Root, expected uuid.UUID) error {
	actual, err := ReadMarker(root)
	if err == nil && actual != expected {
		return ErrRootMarkerMismatch
	}
	return err
}

func OverlappingRoots(a, b string) bool {
	return within(a, b) || within(b, a) ||
		within(LibraryPathKey(a), LibraryPathKey(b)) || within(LibraryPathKey(b), LibraryPathKey(a))
}
