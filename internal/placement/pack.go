package placement

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/uuid"
)

// WalkDownload lists a validated download directory without following symlinks.
func (roots *Roots) WalkDownload(directory string, visit fs.WalkDirFunc) error {
	if !safeRelative(directory) {
		return ErrConflict
	}
	dir, err := openDirectory(roots.downloads, directory, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	return fs.WalkDir(dir.FS(), ".", visit)
}

// CheckPackDestination checks for an occupied path without creating directories.
func CheckPackDestination(library *os.Root, destination string) error {
	if !safeRelative(destination) {
		return ErrConflict
	}
	parent, err := library.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { parent.Close() }()
	parts := strings.Split(destination, string(os.PathSeparator))
	for _, part := range parts[:len(parts)-1] {
		if err := checkLibraryEntry(parent, part, true); err != nil {
			return err
		}
		child, err := childDirectory(parent, part, false)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		parent.Close()
		parent = child
	}
	name := parts[len(parts)-1]
	if err := checkLibraryEntry(parent, name, false); err != nil {
		return err
	}
	if _, err := parent.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(ErrConflict, err)
	}
	return nil
}

func packStage(id uuid.UUID) string {
	return ".bonnyread-import-" + id.String() + ".pack.part"
}

// CommitPack publishes a retained copy and keeps its staged hardlink until
// the catalog transaction commits. Replay accepts an existing destination
// only if the staged name proves it was published by this journal.
func (roots *Roots) CommitPack(ctx context.Context, library *os.Root, id uuid.UUID, effect Effect) error {
	// Pack publication requires durable directory sync after linking the file.
	if runtime.GOOS == "windows" {
		return errors.ErrUnsupported
	}
	if id == uuid.Nil || !safeRelative(effect.Source) || !safeRelative(effect.Destination) {
		return ErrConflict
	}
	target, err := openDirectory(library, filepath.Dir(effect.Destination), true)
	if err != nil {
		return err
	}
	defer target.Close()
	stage, destination := packStage(id), filepath.Base(effect.Destination)
	if err := checkLibraryEntry(target, destination, false); err != nil {
		return err
	}
	placed, placedErr := target.Lstat(destination)
	staged, stageErr := target.Lstat(stage)
	switch {
	case placedErr == nil:
		if stageErr != nil || !staged.Mode().IsRegular() || !os.SameFile(placed, staged) {
			return ErrConflict
		}
	case !errors.Is(placedErr, fs.ErrNotExist):
		return placedErr
	case stageErr != nil && !errors.Is(stageErr, fs.ErrNotExist):
		return stageErr
	}
	if errors.Is(stageErr, fs.ErrNotExist) {
		if err := roots.stagePack(ctx, target, stage, effect); err != nil {
			return err
		}
	} else {
		got, err := inspect(ctx, target, stage)
		if err != nil || got != effect.Fingerprint {
			return errors.Join(ErrConflict, err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if errors.Is(placedErr, fs.ErrNotExist) {
		// Exclusive link, even when a competing file has the same contents.
		if err := target.Link(stage, destination); err != nil {
			return err
		}
	}
	return syncDirectory(target)
}

func (roots *Roots) stagePack(ctx context.Context, target *os.Root, stage string, effect Effect) (result error) {
	source, err := openDirectory(roots.downloads, filepath.Dir(effect.Source), false)
	if err != nil {
		return err
	}
	defer source.Close()
	reader, err := openRegular(source, filepath.Base(effect.Source))
	if err != nil {
		return err
	}
	defer reader.Close()
	if effect.BeforeCopy != nil {
		if err := effect.BeforeCopy(target); err != nil {
			return err
		}
	}
	temporary := packStage(uuid.New())
	writer, err := target.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, target.Remove(temporary), syncDirectory(target)) }()
	got, err := copyFingerprint(ctx, writer, reader)
	if err := errors.Join(err, writer.Sync(), writer.Close()); err != nil {
		return err
	}
	if got != effect.Fingerprint {
		return ErrConflict
	}
	return target.Link(temporary, stage)
}

// CleanPack removes only the journal's staging link after catalog commit.
// The destination is never deleted by pack import.
func CleanPack(library *os.Root, id uuid.UUID, destination string) error {
	// Keep the staging link on platforms without durable directory sync.
	if runtime.GOOS == "windows" {
		return errors.ErrUnsupported
	}
	if id == uuid.Nil || !safeRelative(destination) {
		return ErrConflict
	}
	target, err := openDirectory(library, filepath.Dir(destination), false)
	if err != nil {
		return err
	}
	defer target.Close()
	stage := packStage(id)
	placed, err := target.Lstat(filepath.Base(destination))
	if err != nil || !placed.Mode().IsRegular() {
		return errors.Join(ErrConflict, err)
	}
	staged, err := target.Lstat(stage)
	if errors.Is(err, fs.ErrNotExist) {
		return syncDirectory(target)
	}
	if err != nil || !staged.Mode().IsRegular() || !os.SameFile(placed, staged) {
		return errors.Join(ErrConflict, err)
	}
	return errors.Join(target.Remove(stage), syncDirectory(target))
}

func (roots *Roots) OpenPackLibrary(path string, marker uuid.UUID) (*os.Root, error) {
	if OverlappingRoots(roots.downloadsPath, path) {
		return nil, ErrConflict
	}
	library, err := OpenLibrary(path)
	if err != nil {
		return nil, err
	}
	if err := VerifyMarker(library, marker); err != nil {
		library.Close()
		return nil, err
	}
	return library, nil
}
