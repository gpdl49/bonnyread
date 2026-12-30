// Package placement inspects isolated media roots and replays file placement
// effects owned by Bonnyread's import journal.
package placement

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

// ErrDurablePlacementUnsupported means library writes cannot be committed safely.
var ErrDurablePlacementUnsupported = errors.New("durable library writes are unsupported on this platform")

var ErrConflict = errors.New("library path conflicts with an existing entry")

// LibraryPathKey compares relative paths with canonical Unicode equivalence
// and case folding, independently of the filesystem's comparison rules.
func LibraryPathKey(path string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFD.String(filepath.ToSlash(path))))
}

type Fingerprint struct {
	Size   int64
	SHA256 string
}

type Effect struct {
	// ID is the alphanumeric identifier of the durable import effect.
	ID string
	// AttemptID identifies one placement invocation and is never journaled.
	AttemptID                       uuid.UUID
	Source                          string
	Destination                     string
	RootPath                        string
	RootMarker                      uuid.UUID
	Fingerprint                     Fingerprint
	SourceWitness, PublishedWitness model.FileWitness
	// BeforeCopy checks the opened destination directory for a fresh copy.
	BeforeCopy func(*os.Root) error
	// Mode keeps or gives up the source and so picks the transfer order
	// (IMP-049).
	Mode Mode
	// Mutates means the plan changes the placed file's content, permissions
	// or dates, so the placement must not share the source's inode (IMP-050).
	Mutates bool
	// Methods, when set, replaces the mode's order, for example to force a
	// copy. Mutates still removes hardlink and rename.
	Methods []Method
	// Replaces means the destination is a file of the placement's retire
	// set (IMP-041): an existing file there is retired by BeforePublish
	// instead of refusing the placement.
	Replaces bool
	// BeforePublish runs after the staged copy is verified and before the
	// final name is linked. An upgrade retires the replaced files here, so
	// staging always completes first (IMP-044, IMP-045). A replay that finds
	// the destination already published runs it again with published set,
	// so a step that stopped halfway completes. It must be idempotent.
	BeforePublish func(published bool) error
	// ValidatePublish rechecks the claim and ownership immediately before
	// linking a verified stage, after any preparation callbacks.
	ValidatePublish func() error
	// Journal selects a verified stage and checkpoints publication. Both
	// callbacks run after the file work for that checkpoint has finished.
	Journal *TransferJournal
	// RequireWitness allows adopting an existing destination only if either
	// journal provides publication evidence.
	RequireWitness    bool
	LegacyPublication bool
}

// StagedTransfer identifies the selected stage across successive attempts.
type StagedTransfer struct {
	Name     string
	Transfer Transfer
}

// ErrStageUnselected proves the journal rejected a stage without committing it.
var ErrStageUnselected = errors.New("import journal did not select the stage")

type TransferJournal struct {
	Retired     bool
	KeepStage   bool
	Selected    *StagedTransfer
	Select      func(StagedTransfer) error
	Transformed func() error
	Published   func() error
}

// skipMethod lets tests force a fallback. It is nil in production.
var skipMethod func(Method) bool

type Roots struct {
	downloads     *os.Root
	library       *os.Root
	downloadsPath string
}

func OpenDownloads(downloads string) (*Roots, error) {
	path, err := canonicalDirectory(downloads)
	if err != nil {
		return nil, fmt.Errorf("download root: %w", err)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	return &Roots{downloads: root, downloadsPath: path}, nil
}

func Open(downloads, library string) (*Roots, error) {
	roots, err := OpenDownloads(downloads)
	if err != nil {
		return nil, err
	}
	path, err := canonicalDirectory(library)
	if err == nil && OverlappingRoots(roots.downloadsPath, path) {
		err = errors.New("the download and library roots overlap")
	}
	if err == nil {
		roots.library, err = OpenLibrary(path)
	}
	if err != nil {
		roots.Close()
		return nil, fmt.Errorf("library root: %w", err)
	}
	return roots, nil
}

// Close releases the open roots. A nil or zero Roots holds none, so callers
// may close the result of a failed or partial setup.
func (roots *Roots) Close() error {
	if roots == nil {
		return nil
	}
	var err error
	if roots.downloads != nil {
		err = roots.downloads.Close()
	}
	if roots.library != nil {
		err = errors.Join(err, roots.library.Close())
	}
	return err
}

func canonicalDirectory(name string) (string, error) {
	if !filepath.IsAbs(name) {
		return "", errors.New("media roots must be absolute paths")
	}
	return filepath.EvalSymlinks(name)
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func safeRelative(path string) bool {
	return path != "." && filepath.IsLocal(path) && filepath.Clean(path) == path
}

// DownloadDir approves only the expected category and UUID folder from native
// history. The root must already be mounted at the same path in both services.
func (roots *Roots) DownloadDir(storage, category, marker string) (string, error) {
	if !component(category) || !component(marker) {
		return "", errors.New("invalid download category or marker")
	}
	directory := filepath.Join(category, marker)
	if storage != filepath.Join(roots.downloadsPath, directory) {
		return "", errors.New("history storage differs from the expected download directory")
	}
	dir, err := openDirectory(roots.downloads, directory, false)
	if err != nil {
		return "", err
	}
	return directory, dir.Close()
}

func component(name string) bool {
	return safeRelative(name) && filepath.Base(name) == name
}

// Inspect records file content for a journal effect. It runs before Commit.
func (roots *Roots) Inspect(ctx context.Context, source string) (Fingerprint, error) {
	if !safeRelative(source) {
		return Fingerprint{}, errors.New("invalid source path")
	}
	dir, err := openDirectory(roots.downloads, filepath.Dir(source), false)
	if err != nil {
		return Fingerprint{}, err
	}
	defer dir.Close()
	return inspect(ctx, dir, filepath.Base(source))
}

// Commit publishes a journaled file without overwriting an existing file and
// reports the transfer method it used. It tries the methods of the effect's
// mode in order and falls back when the filesystem cannot make one (IMP-049).
// Every method stages under a private name, verifies the staged content
// against the journal and then links the final name. Replaying a previously
// published effect verifies the existing file's digest.
func (roots *Roots) Commit(ctx context.Context, effect Effect) (Transfer, error) {
	transfer, err := roots.commit(ctx, effect)
	if err == nil {
		series.ImportTransfer(string(transfer.Method), transfer.Method == MethodCopy && linkable(effect))
	}
	return transfer, err
}

// linkable reports whether the effect would have linked or renamed, so a
// copy is a fallback the import must not hide (IMP-091).
func linkable(effect Effect) bool {
	return slices.ContainsFunc(effect.methods(), func(method Method) bool {
		return method == MethodHardlink || method == MethodRename
	})
}

func (roots *Roots) commit(ctx context.Context, effect Effect) (transfer Transfer, commitErr error) {
	if effect.AttemptID == uuid.Nil || !effectID(effect.ID) || !safeRelative(effect.Source) || !safeRelative(effect.Destination) {
		return Transfer{}, errors.New("invalid import effect")
	}
	if err := checkPlacementWrites(); err != nil {
		return Transfer{}, err
	}
	library := roots.library
	if effect.RootPath != "" {
		if OverlappingRoots(roots.downloadsPath, effect.RootPath) {
			return Transfer{}, ErrConflict
		}
		opened, err := OpenLibrary(effect.RootPath)
		if err != nil {
			return Transfer{}, err
		}
		defer opened.Close()
		if err := VerifyMarker(opened, effect.RootMarker); err != nil {
			return Transfer{}, err
		}
		library = opened
	}
	if library == nil {
		return Transfer{}, errors.New("no library root was selected")
	}
	target, err := openDirectory(library, filepath.Dir(effect.Destination), true)
	if err != nil {
		return Transfer{}, err
	}
	defer target.Close()
	destination := filepath.Base(effect.Destination)
	stage := ".bonnyread-import-" + effect.ID + "." + effect.AttemptID.String() + ".part"
	key := LibraryPathKey(destination)
	if strings.HasPrefix(key, ".bonnyread-import-") && strings.HasSuffix(key, ".part") {
		return Transfer{}, errors.New("destination is reserved for the import journal")
	}
	if err := checkLibraryEntry(target, destination, false); err != nil {
		return Transfer{}, err
	}

	published, err := target.Lstat(destination)
	var publicationWitness model.FileWitness
	if err == nil && !(effect.Replaces && effect.Journal != nil && !effect.Journal.Retired) {
		if effect.Journal != nil && effect.Journal.Selected != nil {
			publicationWitness = effect.Journal.Selected.Transfer.PublishedWitness
		}
		verify := VerifyWitness
		if effect.RequireWitness {
			verify = VerifyOwnedWitness
		}
		err = verify(ctx, target, destination, effect.Fingerprint, &publicationWitness, false)
	}
	switch {
	case published != nil && effect.Replaces && (errors.Is(err, ErrConflict) || effect.Journal != nil && !effect.Journal.Retired):
		// The replaced file is retired before the link.
	case err == nil && effect.Journal != nil && !effect.Journal.Retired &&
		(effect.Journal.Selected != nil || effect.RequireWitness && !effect.LegacyPublication):
		return Transfer{}, ErrConflict
	case err == nil:
		var original os.FileInfo
		var sourceWitness model.FileWitness
		if source, err := openDirectory(roots.downloads, filepath.Dir(effect.Source), false); err == nil {
			original, _ = source.Lstat(filepath.Base(effect.Source))
			if original != nil {
				sourceWitness, err = ReadWitness(source, filepath.Base(effect.Source))
				if err != nil {
					source.Close()
					return Transfer{}, err
				}
			}
			source.Close()
		}
		if effect.BeforePublish != nil {
			if err := effect.BeforePublish(true); err != nil {
				return Transfer{}, err
			}
		}
		if err := syncDirectory(target); err != nil {
			return Transfer{}, err
		}
		if effect.Journal != nil {
			if selected := effect.Journal.Selected; selected != nil {
				selected.Transfer.PublishedWitness = publicationWitness
				return selected.Transfer, finishJournalPublication(ctx, target, destination, selected.Name, effect.Fingerprint, effect.Journal)
			}
			transfer := replayedTransfer(effect, original, published)
			transfer.SourceWitness, transfer.PublishedWitness = sourceWitness, publicationWitness
			if err := effect.Journal.Select(StagedTransfer{Transfer: transfer}); err != nil {
				return Transfer{}, err
			}
			if err := effect.Journal.Transformed(); err != nil {
				return Transfer{}, err
			}
			return transfer, effect.Journal.Published()
		}
		transfer := replayedTransfer(effect, original, published)
		transfer.SourceWitness, transfer.PublishedWitness = sourceWitness, publicationWitness
		return transfer, nil
	case !errors.Is(err, fs.ErrNotExist):
		return Transfer{}, err
	}
	publish := func() error {
		if effect.Journal != nil {
			if err := effect.Journal.Transformed(); err != nil {
				return err
			}
		}
		before := effect.BeforePublish
		if effect.RequireWitness {
			before = func(published bool) error {
				if effect.BeforePublish != nil {
					if err := effect.BeforePublish(published); err != nil {
						return err
					}
				}
				saved := transfer.PublishedWitness
				if selected := effect.Journal.Selected; selected != nil {
					saved = selected.Transfer.PublishedWitness
				}
				if err := VerifyOwnedWitness(ctx, target, stage, effect.Fingerprint, &saved, false); err != nil {
					return err
				}
				if effect.ValidatePublish != nil {
					return effect.ValidatePublish()
				}
				return nil
			}
		}
		if err := publishStage(ctx, target, destination, stage, effect.Fingerprint, before, effect.Journal != nil); err != nil {
			return err
		}
		if effect.Journal != nil {
			return finishJournalPublication(ctx, target, destination, stage, effect.Fingerprint, effect.Journal)
		}
		return nil
	}
	if effect.Journal != nil && effect.Journal.Selected != nil {
		selected := effect.Journal.Selected
		stage = selected.Name
		if !component(stage) || !strings.HasPrefix(stage, ".bonnyread-import-"+effect.ID+".") || !strings.HasSuffix(stage, ".part") {
			return Transfer{}, ErrConflict
		}
		verify := VerifyWitness
		if effect.RequireWitness {
			verify = VerifyOwnedWitness
		}
		if err := verify(ctx, target, stage, effect.Fingerprint, &selected.Transfer.PublishedWitness, false); err != nil {
			return Transfer{}, err
		}
		return selected.Transfer, publish()
	}

	source, err := openDirectory(roots.downloads, filepath.Dir(effect.Source), false)
	if err != nil {
		return Transfer{}, err
	}
	defer source.Close()
	name := filepath.Base(effect.Source)
	reader, err := openRegular(source, name)
	if err != nil {
		return Transfer{}, err
	}
	defer reader.Close()
	original, err := reader.Stat()
	if err != nil {
		return Transfer{}, err
	}
	transfer.SourceKey = fileKey(original)
	transfer.SourceWitness = witness(original)
	if transfer.SourceWitness.Key == "" {
		transfer.SourceWitness.Key, err = handleFileKey(reader)
		if err != nil {
			return Transfer{}, err
		}
	}

	// Register cleanup only after an exclusive create, clone or link succeeds.
	selected := false
	cleanup := func() {
		if selected {
			return
		}
		commitErr = errors.Join(commitErr, target.Remove(stage), syncDirectory(target))
	}
	selectAndPublish := func() error {
		verified, err := ReadWitness(target, stage)
		if err != nil {
			return err
		}
		transfer.PublishedWitness = verified
		if effect.Journal != nil {
			if err := syncDirectory(target); err != nil {
				return err
			}
			// The database commit can have an uncertain outcome. Leave the
			// stage for recovery once we ask the journal to select it.
			selected = true
			if err := effect.Journal.Select(StagedTransfer{Name: stage, Transfer: transfer}); err != nil {
				selected = !errors.Is(err, ErrStageUnselected)
				return err
			}
		}
		return publish()
	}
	for _, method := range effect.methods() {
		if skipMethod != nil && skipMethod(method) {
			continue
		}
		transfer.Method = method
		switch method {
		case MethodReflink:
			cloned, err := stageReflink(ctx, source, reader, name, target, stage)
			if err != nil {
				return Transfer{}, err
			}
			if !cloned {
				continue
			}
			defer cleanup()
			if err := verifyStagedClone(ctx, target, stage, original, effect.Fingerprint); err != nil {
				return Transfer{}, err
			}
			err = selectAndPublish()
			return transfer, err
		case MethodHardlink, MethodRename:
			// A same-filesystem move links the stage and keeps the source
			// until Clean, so both names exist until the file is recorded.
			linked, err := stageHardlink(source, target, name, stage)
			if err != nil {
				return Transfer{}, err
			}
			if !linked {
				continue
			}
			defer cleanup()
			if err := verifyStagedHardlink(ctx, target, stage, reader, effect.Fingerprint); err != nil {
				return Transfer{}, err
			}
			err = selectAndPublish()
			return transfer, err
		case MethodCopy:
			if effect.BeforeCopy != nil {
				if err := effect.BeforeCopy(target); err != nil {
					return Transfer{}, err
				}
			}
			writer, err := target.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
			if err != nil {
				return Transfer{}, err
			}
			defer cleanup()
			actual, copyErr := copyFingerprint(ctx, writer, reader)
			syncErr := writer.Sync()
			if err := errors.Join(copyErr, syncErr, writer.Close()); err != nil {
				return Transfer{}, err
			}
			if actual != effect.Fingerprint {
				return Transfer{}, ErrSourceChanged
			}
			err = selectAndPublish()
			return transfer, err
		}
	}
	return Transfer{}, errors.New("no transfer method is available")
}

// RemoveIncompleteStage removes the unselected stage named by the former
// attempt. The planned state guarantees that retirement never used this name.
func RemoveIncompleteStage(root *os.Root, effect Effect, attempt uuid.UUID) error {
	if !effectID(effect.ID) || !safeRelative(effect.Destination) || attempt == uuid.Nil {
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
	stage := ".bonnyread-import-" + effect.ID + "." + attempt.String() + ".part"
	info, err := target.Lstat(stage)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return ErrConflict
	}
	return errors.Join(ignoreMissing(target.Remove(stage)), syncDirectory(target))
}

// finishJournalPublication records publication before dropping the stage's
// extra name. Keep an unexpected inode intact, even when the final content
// can be recognised by fingerprint after a remount.
func finishJournalPublication(ctx context.Context, target *os.Root, destination, stage string, fingerprint Fingerprint, journal *TransferJournal) error {
	if err := syncDirectory(target); err != nil {
		return err
	}
	if err := journal.Published(); err != nil || journal.KeepStage {
		return err
	}
	return removePublishedStage(ctx, target, destination, stage, fingerprint)
}

func removePublishedStage(ctx context.Context, target *os.Root, destination, stage string, fingerprint Fingerprint) error {
	if stage == "" {
		return nil
	}
	staged, err := target.Lstat(stage)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	published, err := target.Lstat(destination)
	if err != nil {
		return err
	}
	if !staged.Mode().IsRegular() {
		return ErrConflict
	}
	if !os.SameFile(staged, published) {
		if err := VerifyFingerprint(ctx, target, stage, fingerprint); err != nil {
			return err
		}
	}
	return errors.Join(ignoreMissing(target.Remove(stage)), syncDirectory(target))
}

// CleanSelectedStage removes the stage chosen by the journal after Record.
func CleanSelectedStage(ctx context.Context, root *os.Root, effect Effect, stage string) error {
	if stage == "" {
		return nil
	}
	if !safeRelative(effect.Destination) || !component(stage) ||
		!strings.HasPrefix(stage, ".bonnyread-import-"+effect.ID+".") || !strings.HasSuffix(stage, ".part") {
		return ErrConflict
	}
	target, err := openDirectory(root, filepath.Dir(effect.Destination), false)
	if err != nil {
		return err
	}
	defer target.Close()
	if effect.RequireWitness {
		saved := effect.PublishedWitness
		if err := VerifyOwnedWitness(ctx, target, stage, effect.Fingerprint, &saved, false); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		return errors.Join(ignoreMissing(target.Remove(stage)), syncDirectory(target))
	}
	return removePublishedStage(ctx, target, filepath.Base(effect.Destination), stage, effect.Fingerprint)
}

func publishStage(ctx context.Context, target *os.Root, destination, stage string, fingerprint Fingerprint, before func(bool) error, journaled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if before != nil {
		if err := before(false); err != nil {
			return err
		}
	}
	if err := checkLibraryEntry(target, destination, false); err != nil {
		return err
	}

	if err := target.Link(stage, destination); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("publish journaled file: %w", err)
		}
		if err := checkLibraryEntry(target, destination, false); err != nil {
			return err
		}
		if journaled {
			prepared, err := target.Lstat(stage)
			if err != nil {
				return err
			}
			published, err := target.Lstat(destination)
			if err != nil {
				return err
			}
			if !os.SameFile(prepared, published) {
				return ErrConflict
			}
			return nil
		}
		got, err := inspect(ctx, target, destination)
		if err != nil {
			return err
		}
		if got != fingerprint {
			return ErrConflict
		}
	}
	return nil
}

func effectID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, char := range id {
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'z' || char == '-') {
			return false
		}
	}
	return true
}

func openDirectory(root *os.Root, relative string, create bool) (*os.Root, error) {
	current, err := root.OpenRoot(".")
	if err != nil || relative == "." {
		return current, err
	}
	for _, part := range strings.Split(relative, string(os.PathSeparator)) {
		next, err := childDirectory(current, part, create)
		current.Close()
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

func childDirectory(root *os.Root, part string, create bool) (*os.Root, error) {
	if create {
		if err := checkLibraryEntry(root, part, true); err != nil {
			return nil, err
		}
	}
	before, err := root.Lstat(part)
	if create && errors.Is(err, fs.ErrNotExist) {
		if err := root.Mkdir(part, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if err := syncDirectory(root); err != nil {
			return nil, err
		}
		before, err = root.Lstat(part)
	}
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, errors.New("media path ancestor is not a real directory")
	}
	child, err := root.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	during, err := child.Stat(".")
	if err != nil || !os.SameFile(before, during) {
		child.Close()
		return nil, errors.New("media path ancestor changed during open")
	}
	return child, nil
}

// checkLibraryEntry also rejects aliases on filesystems that would otherwise
// resolve a differently spelled name to the same entry. Exact directories
// and regular files are checked again by the rooted open operations.
func checkLibraryEntry(root *os.Root, name string, directory bool) error {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	key := LibraryPathKey(name)
	for _, entry := range entries {
		if LibraryPathKey(entry.Name()) != key {
			continue
		}
		if entry.Name() != name || directory && !entry.IsDir() || !directory && !entry.Type().IsRegular() {
			return ErrConflict
		}
	}
	return nil
}

func openRegular(root *os.Root, name string) (*os.File, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errors.New("media file is not a regular file")
	}
	file, err := openRegularFile(root, name)
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) {
		file.Close()
		return nil, errors.New("media file changed during open")
	}
	return file, nil
}

func inspect(ctx context.Context, root *os.Root, name string) (Fingerprint, error) {
	reader, err := openRegular(root, name)
	if err != nil {
		return Fingerprint{}, err
	}
	defer reader.Close()
	return copyFingerprint(ctx, io.Discard, reader)
}

type contentReadCounterKey struct{}

func copyFingerprint(ctx context.Context, target io.Writer, source io.Reader) (Fingerprint, error) {
	digest := sha256.New()
	destination := io.MultiWriter(target, digest)
	buffer := make([]byte, 128<<10)
	var size int64
	countRead, _ := ctx.Value(contentReadCounterKey{}).(func(int))
	for {
		if err := ctx.Err(); err != nil {
			return Fingerprint{}, err
		}
		count, readErr := source.Read(buffer)
		if countRead != nil {
			countRead(count)
		}
		written, err := destination.Write(buffer[:count])
		if err != nil {
			return Fingerprint{}, err
		}
		size += int64(written)
		if errors.Is(readErr, io.EOF) {
			return Fingerprint{Size: size, SHA256: hex.EncodeToString(digest.Sum(nil))}, nil
		}
		if readErr != nil {
			return Fingerprint{}, readErr
		}
	}
}

// LibraryFiles lists regular media entries under the library root. Acceptance
// matches a path to the monitored movie. The scan never opens media or sidecars.
func (roots *Roots) LibraryFiles(accept func(path string) bool) (map[string]int64, error) {
	return LibraryFiles(roots.library, accept)
}

func LibraryFiles(root *os.Root, accept func(path string) bool) (map[string]int64, error) {
	result := make(map[string]int64)
	err := fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !accept(path) {
			return nil
		}
		parent, err := openDirectory(root, filepath.Dir(path), false)
		if err != nil {
			return err
		}
		defer parent.Close()
		info, err := parent.Lstat(filepath.Base(path))
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			result[path] = info.Size()
		}
		return nil
	})
	return result, err
}

// DownloadFile returns the one supported video in the verified download
// directory. The first slice requires an unambiguous single-file payload.
func (roots *Roots) DownloadFile(directory string) (string, error) {
	if !safeRelative(directory) {
		return "", errors.New("invalid download directory")
	}
	dir, err := openDirectory(roots.downloads, directory, false)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return "", err
	}
	var file string
	for _, entry := range entries {
		if !videoPath(entry.Name()) {
			continue
		}
		if !entry.Type().IsRegular() || file != "" {
			return "", errors.New("ambiguous or unsafe video payload")
		}
		file = filepath.Join(directory, entry.Name())
	}
	if file == "" {
		return "", errors.New("video payload not found")
	}
	return file, nil
}
