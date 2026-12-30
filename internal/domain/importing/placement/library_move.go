package placement

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

func libraryMoveStage(id, to string) string {
	return filepath.Join(filepath.Dir(to), ".bonnyread-import-"+id+"."+filepath.Base(to)+".part")
}

func StageLibraryMove(ctx context.Context, root *os.Root, id, from, to string, want Fingerprint) error {
	from, to = filepath.FromSlash(from), filepath.FromSlash(to)
	if !effectID(id) || !safeRelative(from) || to != "" && !safeRelative(to) {
		return ErrConflict
	}
	if to == "" {
		return VerifyFingerprint(ctx, root, from, want)
	}
	dir, err := openDirectory(root, filepath.Dir(to), true)
	if err != nil {
		return err
	}
	defer dir.Close()
	stage := libraryMoveStage(id, to)
	if _, err := root.Lstat(stage); errors.Is(err, fs.ErrNotExist) {
		if err := VerifyFingerprint(ctx, root, from, want); err != nil {
			return err
		}
		if err := root.Link(from, stage); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := VerifyFingerprint(ctx, root, stage, want); err != nil {
		return err
	}
	return syncDirectory(dir)
}

func PublishLibraryMove(ctx context.Context, root *os.Root, id, to string, want Fingerprint) error {
	to = filepath.FromSlash(to)
	if !effectID(id) || !safeRelative(to) {
		return ErrConflict
	}
	dir, err := openDirectory(root, filepath.Dir(to), false)
	if err != nil {
		return err
	}
	defer dir.Close()
	stage := filepath.Base(libraryMoveStage(id, to))
	if err := VerifyFingerprint(ctx, dir, stage, want); err != nil {
		return err
	}
	if err := checkLibraryEntry(dir, filepath.Base(to), false); err != nil {
		return err
	}
	if err := dir.Link(stage, filepath.Base(to)); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		if err := VerifyFingerprint(ctx, dir, filepath.Base(to), want); err != nil {
			return err
		}
	}
	return syncDirectory(dir)
}

func CleanLibraryMove(ctx context.Context, root *os.Root, id, from, to string, want Fingerprint) error {
	from, to = filepath.FromSlash(from), filepath.FromSlash(to)
	if !effectID(id) || !safeRelative(from) || to != "" && !safeRelative(to) {
		return ErrConflict
	}
	names := []string{RetiredName(from, id)}
	if to != "" {
		names = append(names, libraryMoveStage(id, to))
	}
	for _, name := range names {
		dir, err := openDirectory(root, filepath.Dir(name), false)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		err = removeLibraryMoveFile(ctx, dir, filepath.Base(name), want)
		if err := errors.Join(err, dir.Close()); err != nil {
			return err
		}
	}
	return nil
}

func removeLibraryMoveFile(ctx context.Context, dir *os.Root, name string, want Fingerprint) error {
	if _, err := dir.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := VerifyFingerprint(ctx, dir, name, want); err != nil {
		return err
	}
	return errors.Join(ignoreMissing(dir.Remove(name)), syncDirectory(dir))
}
