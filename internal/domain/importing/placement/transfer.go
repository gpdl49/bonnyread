package placement

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// Method is the transfer method a placement actually used (06-import.md
// IMP-055). The values match catalog_files.transfer.
type Method string

const (
	MethodRename   Method = "rename"
	MethodReflink  Method = "reflink"
	MethodHardlink Method = "hardlink"
	MethodCopy     Method = "copy"
	MethodInPlace  Method = "in_place"
)

// Mode says whether the import keeps or gives up its source (IMP-049).
type Mode uint8

const (
	// ModeRetain keeps the source, for example a torrent that is still
	// seeding: reflink, then hardlink, then a verified copy.
	ModeRetain Mode = iota
	// ModeRelease gives up the source after the library file is recorded,
	// for example a finished Usenet download: rename on the same filesystem,
	// then reflink, then a verified copy. ReleaseSource unlinks the source
	// in the journal's Clean step, after Record.
	ModeRelease
)

// Transfer describes how Commit placed a file.
type Transfer struct {
	Method Method
	// SourceKey is the source's device:inode in hex, as in
	// catalog_files.file_key. Empty where the platform has no inode.
	SourceKey string
}

// methods lists the transfer methods to try in order (IMP-049). A placement
// that mutates content, permissions or dates never shares the source's inode
// (IMP-050), so it skips hardlink and rename and copies when reflink fails.
func (effect Effect) methods() []Method {
	if len(effect.Methods) > 0 {
		if !effect.Mutates {
			return effect.Methods
		}
		var methods []Method
		for _, method := range effect.Methods {
			if method != MethodHardlink && method != MethodRename {
				methods = append(methods, method)
			}
		}
		return methods
	}
	switch {
	case effect.Mode == ModeRelease && effect.Mutates:
		return []Method{MethodReflink, MethodCopy}
	case effect.Mode == ModeRelease:
		return []Method{MethodRename, MethodReflink, MethodCopy}
	case effect.Mutates:
		return []Method{MethodReflink, MethodCopy}
	default:
		return []Method{MethodReflink, MethodHardlink, MethodCopy}
	}
}

// ReleaseSource is the Clean step of a released source (IMP-044, IMP-056):
// once the library file is recorded it unlinks the source and removes the
// source directories it leaves empty, below the download root's top-level
// directory. It checks that the published file still has the journaled size,
// so a wrong journal never deletes the only copy; a missing or different
// published file gives ErrConflict. Replay is idempotent: a
// missing source is success.
func (roots *Roots) ReleaseSource(effect Effect) error {
	if !safeRelative(effect.Source) || !safeRelative(effect.Destination) || effect.RootPath == "" {
		return errors.New("invalid import effect")
	}
	library, err := OpenLibrary(effect.RootPath)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := VerifyMarker(library, effect.RootMarker); err != nil {
		return err
	}
	if err := VerifyFingerprint(context.Background(), library, effect.Destination, effect.Fingerprint); err != nil {
		return err
	}
	dir := filepath.Dir(effect.Source)
	source, err := openDirectory(roots.downloads, dir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	name := filepath.Base(effect.Source)
	if err := VerifyFingerprint(context.Background(), source, name, effect.Fingerprint); err != nil {
		closeErr := source.Close()
		if _, statErr := roots.downloads.Lstat(effect.Source); errors.Is(statErr, fs.ErrNotExist) {
			return closeErr
		}
		return errors.Join(err, closeErr)
	}
	err = source.Remove(name)
	err = errors.Join(ignoreMissing(err), syncDirectory(source), source.Close())
	if err != nil {
		return err
	}
	return roots.removeEmptyParents(dir)
}

// InspectLibrary reads evidence through the configured root marker.
func InspectLibrary(ctx context.Context, path string, marker uuid.UUID, name string) (Fingerprint, error) {
	root, err := OpenLibrary(path)
	if err != nil {
		return Fingerprint{}, err
	}
	defer root.Close()
	if err := VerifyMarker(root, marker); err != nil {
		return Fingerprint{}, err
	}
	if !safeRelative(name) {
		return Fingerprint{}, ErrConflict
	}
	return inspect(ctx, root, name)
}

// VerifyFingerprint checks saved content before a destructive cleanup. Old
// journals without a digest can still use the size check at read-only callers.
func VerifyFingerprint(ctx context.Context, root *os.Root, name string, expected Fingerprint) error {
	if !safeRelative(name) || expected.SHA256 == "" {
		return ErrConflict
	}
	actual, err := inspect(ctx, root, name)
	if errors.Is(err, fs.ErrNotExist) || err == nil && actual != expected {
		return ErrConflict
	}
	return err
}

// VerifyPublishedFile checks that the journaled destination still holds a
// regular file of the recorded size before cleanup may delete its source.
func VerifyPublishedFile(library *os.Root, destination string, size int64) error {
	if !safeRelative(destination) {
		return ErrConflict
	}
	target, err := openDirectory(library, filepath.Dir(destination), false)
	if err != nil {
		return publishedError(err)
	}
	defer target.Close()
	published, err := target.Lstat(filepath.Base(destination))
	if err != nil {
		return publishedError(err)
	}
	if !published.Mode().IsRegular() || published.Size() != size {
		return ErrConflict
	}
	return nil
}

// removeEmptyParents removes dir and its empty ancestors, keeping the
// download root's top-level directories (the client's categories).
func (roots *Roots) removeEmptyParents(dir string) error {
	for strings.Contains(dir, string(os.PathSeparator)) {
		parent := filepath.Dir(dir)
		parentRoot, err := openDirectory(roots.downloads, parent, false)
		if err != nil {
			return ignoreMissing(err)
		}
		err = parentRoot.Remove(filepath.Base(dir))
		syncErr := syncDirectory(parentRoot)
		parentRoot.Close()
		if err != nil {
			// Not empty, or already gone: either way this branch is done.
			return nil
		}
		if syncErr != nil {
			return syncErr
		}
		dir = parent
	}
	return nil
}

func publishedError(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: published file: %w", ErrConflict, err)
	}
	return fmt.Errorf("published file: %w", err)
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// replayedTransfer reports the method of a file that an earlier attempt
// published. A file sharing the source's inode was linked; anything else is
// reported as a copy, because a reflink cannot be told from a copy without
// filesystem-specific extent queries.
func replayedTransfer(effect Effect, source, published os.FileInfo) Transfer {
	transfer := Transfer{Method: MethodCopy}
	if source != nil {
		transfer.SourceKey = fileKey(source)
		if os.SameFile(source, published) {
			transfer.Method = MethodHardlink
			if effect.Mode == ModeRelease {
				transfer.Method = MethodRename
			}
		}
	}
	return transfer
}

// stageReflink clones the open source into a new stage file. It reports false
// when the filesystem cannot clone, so the caller falls back.
func stageReflink(ctx context.Context, source *os.Root, reader *os.File, name string, target *os.Root, stage string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return cloneFile(source, reader, name, target, stage)
}
