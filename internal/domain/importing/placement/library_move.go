package placement

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func libraryMoveStage(id, to string) string {
	return filepath.Join(filepath.Dir(to), ".bonnyread-import-"+id+"."+filepath.Base(to)+".part")
}

func StageLibraryMove(ctx context.Context, root *os.Root, id, from, to string, want Fingerprint, saved model.FileWitness) error {
	from, to = filepath.FromSlash(from), filepath.FromSlash(to)
	if !effectID(id) || !safeRelative(from) || to != "" && !safeRelative(to) {
		return ErrConflict
	}
	if to == "" {
		return VerifyWitness(ctx, root, from, want, &saved, false)
	}
	dir, err := openDirectory(root, filepath.Dir(to), true)
	if err != nil {
		return err
	}
	defer dir.Close()
	stage := libraryMoveStage(id, to)
	if _, err := root.Lstat(stage); errors.Is(err, fs.ErrNotExist) {
		if err := VerifyWitness(ctx, root, from, want, &saved, false); err != nil {
			return err
		}
		if err := root.Link(from, stage); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := VerifyWitness(ctx, root, stage, want, &saved, true); err != nil {
		return err
	}
	return syncDirectory(dir)
}

// VerifyLibraryMoveSource checks the path about to retire. When a remount
// changed its identity, the operation's stage can still prove that the old
// name refers to the same file.
func VerifyLibraryMoveSource(ctx context.Context, root *os.Root, id, from, to string, want Fingerprint, saved model.FileWitness) error {
	from, to = filepath.FromSlash(from), filepath.FromSlash(to)
	if !effectID(id) || !safeRelative(from) || to != "" && !safeRelative(to) {
		return ErrConflict
	}
	retired := RetiredName(from, id)
	if _, err := root.Lstat(retired); err == nil {
		return VerifyWitness(ctx, root, retired, want, &saved, true)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return verifyLiveLibraryMoveSource(ctx, root, id, from, to, want, &saved)
}

func verifyLiveLibraryMoveSource(ctx context.Context, root *os.Root, id, from, to string, want Fingerprint, saved *model.FileWitness) error {
	err := VerifyWitness(ctx, root, from, want, saved, false)
	if err == nil || !errors.Is(err, ErrConflict) || to == "" {
		return err
	}
	stage := libraryMoveStage(id, to)
	selected := *saved
	if err := VerifyWitness(ctx, root, stage, want, &selected, true); err != nil {
		return err
	}
	before, err := ReadWitness(root, from)
	if err != nil || selected.Key == "" || before != selected {
		return errors.Join(ErrConflict, err)
	}
	*saved = before
	return nil
}

func PublishLibraryMove(ctx context.Context, root *os.Root, id, to string, want Fingerprint, saved model.FileWitness) error {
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
	if err := VerifyWitness(ctx, dir, stage, want, &saved, true); err != nil {
		return err
	}
	if err := checkLibraryEntry(dir, filepath.Base(to), false); err != nil {
		return err
	}
	if err := dir.Link(stage, filepath.Base(to)); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return err
		}
		staged, err := dir.Lstat(stage)
		if err != nil {
			return err
		}
		final, err := dir.Lstat(filepath.Base(to))
		if err != nil {
			return err
		}
		if !os.SameFile(staged, final) {
			return errors.Join(ErrConflict, fs.ErrExist)
		}
	}
	return syncDirectory(dir)
}

func CleanLibraryMove(ctx context.Context, root *os.Root, id, from, to string, want Fingerprint, saved model.FileWitness) error {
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
		err = removeLibraryMoveFile(ctx, dir, filepath.Base(name), want, saved)
		if err := errors.Join(err, dir.Close()); err != nil {
			return err
		}
	}
	return nil
}

func removeLibraryMoveFile(ctx context.Context, dir *os.Root, name string, want Fingerprint, saved model.FileWitness) error {
	if _, err := dir.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := VerifyWitness(ctx, dir, name, want, &saved, true); err != nil {
		return err
	}
	return errors.Join(ignoreMissing(dir.Remove(name)), syncDirectory(dir))
}

// UndoLibraryMove restores the retired name without replacing another
// file. It removes extra names only while the restored original names
// the same file.
func UndoLibraryMove(ctx context.Context, root *os.Root, id, from, to string, want Fingerprint, saved model.FileWitness) error {
	from, to = filepath.FromSlash(from), filepath.FromSlash(to)
	if !effectID(id) || !safeRelative(from) || to != "" && !safeRelative(to) {
		return ErrConflict
	}
	retired := RetiredName(from, id)
	info, err := root.Lstat(retired)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if info != nil {
		if err := VerifyWitness(ctx, root, retired, want, &saved, true); err != nil {
			return err
		}
		marker, err := ReadMarker(root)
		if err != nil {
			return err
		}
		if err := Unretire(root.Name(), marker, from, id); err != nil {
			return err
		}
		if _, err := root.Lstat(retired); !errors.Is(err, fs.ErrNotExist) {
			return errors.Join(ErrConflict, err)
		}
	}
	original := saved
	if err := verifyLiveLibraryMoveSource(ctx, root, id, from, to, want, &original); err != nil {
		return fmt.Errorf("cannot confirm restored rename source %q: %w", from, err)
	}
	if to == "" || to == from {
		return nil
	}
	if LibraryPathKey(from) == LibraryPathKey(to) {
		// On a case-insensitive filesystem both spellings can resolve to
		// one entry. Only remove the private stage after checking the
		// original spelling is present.
		dir, err := openDirectory(root, filepath.Dir(from), false)
		if err != nil {
			return err
		}
		err = errors.Join(checkLibraryEntry(dir, filepath.Base(from), false), dir.Close())
		if err != nil {
			return err
		}
		return removeRenameLink(root, from, libraryMoveStage(id, to), original, false)
	}
	if err := removeRenameLink(root, from, to, original, true); err != nil {
		return err
	}
	return removeRenameLink(root, from, libraryMoveStage(id, to), original, false)
}

func removeRenameLink(root *os.Root, from, name string, original model.FileWitness, destination bool) error {
	dir, err := openDirectory(root, filepath.Dir(name), false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	name = filepath.Base(name)
	current, err := ReadWitness(dir, name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	restored, err := ReadWitness(root, from)
	if err != nil || restored != original {
		return fmt.Errorf("cannot recheck restored rename source %q: %w", from, errors.Join(ErrConflict, err))
	}
	if original.Key == "" || current != original {
		// An unrelated file may have blocked publication. Keep it.
		// A plausible publication with an unverified identity needs review.
		if destination && current.Key != original.Key &&
			(current.Size != original.Size || current.ModifiedNS != original.ModifiedNS) {
			return nil
		}
		return fmt.Errorf("%w: rename path %q does not match restored source %q", ErrConflict, name, from)
	}
	return errors.Join(ignoreMissing(dir.Remove(name)), syncDirectory(dir))
}
