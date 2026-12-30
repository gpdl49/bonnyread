package placement

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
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
	target, err := openExistingPackTarget(library, destination)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer target.Close()
	name := filepath.Base(destination)
	if err := checkLibraryEntry(target, name, false); err != nil {
		return err
	}
	if _, err := target.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		return errors.Join(ErrConflict, err)
	}
	return nil
}

func openExistingPackTarget(library *os.Root, destination string) (*os.Root, error) {
	parent, err := library.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	parts := strings.Split(destination, string(os.PathSeparator))
	for _, part := range parts[:len(parts)-1] {
		if err := checkLibraryEntry(parent, part, true); err != nil {
			parent.Close()
			return nil, err
		}
		child, err := childDirectory(parent, part, false)
		parent.Close()
		if err != nil {
			return nil, err
		}
		parent = child
	}
	return parent, nil
}

func packStage(id uuid.UUID) string {
	return ".bonnyread-import-" + id.String() + ".pack.part"
}

// OpenPackTarget creates the journaled destination's parent under the caller's
// write fence. The caller holds the directory open through preparation.
func OpenPackTarget(library *os.Root, destination string) (*os.Root, error) {
	key := LibraryPathKey(filepath.Base(destination))
	if !safeRelative(destination) || strings.HasPrefix(key, ".bonnyread-import-") && strings.HasSuffix(key, ".part") {
		return nil, ErrConflict
	}
	return openDirectory(library, filepath.Dir(destination), true)
}

// PreparedPack holds a verified file in the destination directory, either a
// private temporary copy or the existing journal stage left by a prior attempt.
type PreparedPack struct {
	target      *os.Root
	id          uuid.UUID
	destination string
	name        string
	temporary   bool
	info        os.FileInfo
	changed     time.Time
	method      Method
}

// Method reports how a new private file was made: reflink or copy. It is
// empty when PreparePack found an earlier attempt's stage.
func (prepared *PreparedPack) Method() Method { return prepared.method }

func packLinks(target *os.Root, stage, destination string) (placed, staged os.FileInfo, err error) {
	if err := checkLibraryEntry(target, destination, false); err != nil {
		return nil, nil, err
	}
	placed, placedErr := target.Lstat(destination)
	staged, stageErr := target.Lstat(stage)
	switch {
	case placedErr == nil:
		if stageErr != nil || !staged.Mode().IsRegular() || !os.SameFile(placed, staged) {
			return nil, nil, ErrConflict
		}
	case !errors.Is(placedErr, fs.ErrNotExist):
		return nil, nil, placedErr
	}
	if stageErr != nil && !errors.Is(stageErr, fs.ErrNotExist) {
		return nil, nil, stageErr
	}
	return placed, staged, nil
}

// PreparePack hashes a replay stage or copies and hashes a new private file.
// It leaves both the journal stage and the final name for fenced publication.
func (roots *Roots) PreparePack(ctx context.Context, target *os.Root, id uuid.UUID, effect Effect) (*PreparedPack, error) {
	if id == uuid.Nil || !safeRelative(effect.Source) || !safeRelative(effect.Destination) {
		return nil, ErrConflict
	}
	stage := packStage(id)
	_, staged, err := packLinks(target, stage, filepath.Base(effect.Destination))
	if err != nil {
		return nil, err
	}
	prepared := &PreparedPack{target: target, id: id, destination: effect.Destination, name: stage}
	if staged != nil {
		reader, err := openRegular(target, stage)
		if err != nil {
			return nil, errors.Join(ErrConflict, err)
		}
		defer reader.Close()
		if err := prepared.capture(reader); err != nil {
			return nil, err
		}
		got, err := copyFingerprint(ctx, io.Discard, reader)
		if err != nil || got != effect.Fingerprint {
			return nil, errors.Join(ErrConflict, err)
		}
	} else if err := roots.copyPack(ctx, prepared, effect); err != nil {
		return nil, err
	}
	return prepared, nil
}

func (roots *Roots) copyPack(ctx context.Context, prepared *PreparedPack, effect Effect) (result error) {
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
	prepared.name = ".bonnyread-import-" + prepared.id.String() + "." + uuid.NewString() + ".pack.part"
	// A pack file must be private, so it is never hardlinked: reflink first,
	// then a verified copy (IMP-049, IMP-050).
	if (skipMethod == nil || !skipMethod(MethodReflink)) && (len(effect.Methods) == 0 || slices.Contains(effect.Methods, MethodReflink)) {
		cloned, err := stageReflink(ctx, source, reader, filepath.Base(effect.Source), prepared.target, prepared.name)
		if err != nil {
			return err
		}
		if cloned {
			prepared.temporary, prepared.method = true, MethodReflink
			return prepared.verifyClone(ctx, reader, effect.Fingerprint)
		}
	}
	if effect.BeforeCopy != nil {
		if err := effect.BeforeCopy(prepared.target); err != nil {
			return err
		}
	}
	prepared.method = MethodCopy
	writer, err := prepared.target.OpenFile(prepared.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	prepared.temporary = true
	defer func() {
		if result != nil {
			result = errors.Join(result, prepared.Close())
		}
	}()
	prepared.info, err = writer.Stat()
	if err != nil {
		return errors.Join(err, writer.Close())
	}
	got, err := copyFingerprint(ctx, writer, reader)
	if err := errors.Join(err, writer.Sync(), prepared.capture(writer), writer.Close()); err != nil {
		return err
	}
	if got != effect.Fingerprint {
		return ErrConflict
	}
	return nil
}

// verifyClone captures a reflinked stage and checks its content. On failure
// it removes the stage.
func (prepared *PreparedPack) verifyClone(ctx context.Context, source *os.File, want Fingerprint) (result error) {
	defer func() {
		if result != nil {
			result = errors.Join(result, prepared.Close())
		}
	}()
	clone, err := openRegular(prepared.target, prepared.name)
	if err != nil {
		return err
	}
	defer clone.Close()
	original, err := source.Stat()
	if err != nil {
		return err
	}
	if err := prepared.capture(clone); err != nil {
		return err
	}
	if os.SameFile(original, prepared.info) {
		return errors.New("reflink did not create a new file")
	}
	got, err := copyFingerprint(ctx, io.Discard, clone)
	if err != nil {
		return err
	}
	if got != want {
		return ErrConflict
	}
	return nil
}

func (prepared *PreparedPack) capture(file *os.File) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	changed, err := packChangeTime(file)
	if err != nil {
		return err
	}
	prepared.info, prepared.changed = info, changed
	return nil
}

// Publish revalidates the verified file and directory in the caller's write
// fence before linking either durable name. Both links are exclusive.
func (prepared *PreparedPack) Publish(ctx context.Context, library *os.Root) error {
	target, err := openExistingPackTarget(library, prepared.destination)
	if err != nil {
		return err
	}
	defer target.Close()
	before, err := prepared.target.Stat(".")
	if err != nil {
		return err
	}
	now, err := target.Stat(".")
	if err != nil || !os.SameFile(before, now) {
		return errors.Join(ErrConflict, err)
	}
	stage, destination := packStage(prepared.id), filepath.Base(prepared.destination)
	placed, staged, err := packLinks(target, stage, destination)
	if err != nil {
		return err
	}
	if prepared.temporary && staged != nil || !prepared.temporary && staged == nil {
		return ErrConflict
	}
	file, err := openRegular(target, prepared.name)
	if err != nil {
		return errors.Join(ErrConflict, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	changed, err := packChangeTime(file)
	if err != nil {
		return err
	}
	if staged != nil && !os.SameFile(staged, info) || !os.SameFile(prepared.info, info) || prepared.info.Size() != info.Size() ||
		!prepared.info.ModTime().Equal(info.ModTime()) || !prepared.changed.Equal(changed) {
		return ErrConflict
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if prepared.temporary {
		if err := target.Link(prepared.name, stage); err != nil {
			return err
		}
	}
	if placed == nil {
		if err := target.Link(stage, destination); err != nil {
			return err
		}
	}
	return syncDirectory(target)
}

// Close removes only the private temporary name. A journal stage belongs to
// the fenced operation and survives an interrupted catalog commit.
func (prepared *PreparedPack) Close() error {
	if !prepared.temporary {
		return nil
	}
	got, err := prepared.target.Lstat(prepared.name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || prepared.info == nil || !os.SameFile(prepared.info, got) {
		return errors.Join(ErrConflict, err)
	}
	return errors.Join(prepared.target.Remove(prepared.name), syncDirectory(prepared.target))
}

// LegacyPackPublished verifies publication evidence that predates ImportOp.
func LegacyPackPublished(ctx context.Context, library *os.Root, id uuid.UUID, destination string, fingerprint Fingerprint) (bool, error) {
	if id == uuid.Nil || !safeRelative(destination) {
		return false, ErrConflict
	}
	target, err := openExistingPackTarget(library, destination)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer target.Close()
	staged, err := target.Lstat(packStage(id))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	final := filepath.Base(destination)
	placed, err := target.Lstat(final)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !os.SameFile(staged, placed) {
		return false, ErrConflict
	}
	if err := VerifyFingerprint(ctx, target, packStage(id), fingerprint); err != nil {
		return false, err
	}
	if err := VerifyFingerprint(ctx, target, final, fingerprint); err != nil {
		return false, err
	}
	return true, nil
}

// CleanLegacyPack removes a previous schema's stage only after verifying the
// content at both the stage and recorded destination.
func CleanLegacyPack(ctx context.Context, library *os.Root, id uuid.UUID, destination string, fingerprint Fingerprint) error {
	target, err := openExistingPackTarget(library, destination)
	if err != nil {
		return err
	}
	defer target.Close()
	stage := packStage(id)
	if _, err := target.Lstat(stage); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := VerifyFingerprint(ctx, target, stage, fingerprint); err != nil {
		return err
	}
	if err := VerifyFingerprint(ctx, target, filepath.Base(destination), fingerprint); err != nil {
		return err
	}
	return errors.Join(ignoreMissing(target.Remove(stage)), syncDirectory(target))
}

// CleanPack removes only the journal's staging link after catalog commit.
// The destination is never deleted by pack import.
func CleanPack(library *os.Root, id uuid.UUID, destination string) error {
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

// UndoPackPlacement removes only an unpublished catalogue effect's own
// names. An edited or replaced destination is left for the operator.
func UndoPackPlacement(ctx context.Context, root *os.Root, effect Effect, staged StagedTransfer) error {
	if staged.Transfer.PublishedWitness.Key == "" {
		return nil
	}
	if !safeRelative(effect.Destination) || staged.Name != "" && (!component(staged.Name) ||
		!strings.HasPrefix(staged.Name, ".bonnyread-import-"+effect.ID+".") || !strings.HasSuffix(staged.Name, ".part")) {
		return ErrConflict
	}
	target, err := openDirectory(root, filepath.Dir(effect.Destination), false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer target.Close()
	for _, name := range []string{filepath.Base(effect.Destination), staged.Name} {
		if name == "" {
			continue
		}
		saved := staged.Transfer.PublishedWitness
		current, err := ReadWitness(target, name)
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrConflict) {
			continue
		}
		if err != nil {
			return err
		}
		if current.Key != saved.Key {
			continue
		}
		if name != staged.Name {
			// Verify content before deleting a visible name. A private hidden
			// link can still be removed when this inode was edited in place.
			if err := VerifyWitness(ctx, target, name, effect.Fingerprint, &saved, false); err != nil {
				if errors.Is(err, ErrConflict) {
					continue
				}
				return err
			}
			if saved.Key != current.Key {
				continue
			}
		}
		if err := ignoreMissing(target.Remove(name)); err != nil {
			return err
		}
	}
	return syncDirectory(target)
}

// VerifyOwnedWitness requires the known inode to remain at the pack path.
// Legacy recorded paths without a witness are verified using their digest.
func VerifyOwnedWitness(ctx context.Context, root *os.Root, name string, expected Fingerprint, saved *model.FileWitness, owned bool) error {
	current, err := ReadWitness(root, name)
	if err != nil {
		return errors.Join(ErrConflict, err)
	}
	if saved.Key != "" && current.Key != saved.Key {
		return ErrConflict
	}
	return verifyWitness(current, expected, saved, owned, func() (Fingerprint, error) {
		return inspect(ctx, root, name)
	})
}

var ErrSourceChanged = errors.New("source changed after import was planned")
