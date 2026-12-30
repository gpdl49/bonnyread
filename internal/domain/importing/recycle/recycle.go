// Package recycle moves retired library files into a recycle bin and purges
// them after the retention (06-import.md IMP-087, IMP-088).
//
// A bin is a directory outside every library root. A retired file keeps its
// root-relative directory under <bin>/<root id>/, so files of different roots
// never collide; a name that is already taken gets a UTC timestamp suffix.
// Retiring is a hardlink and an unlink when the bin is on the root's
// filesystem, as IMP-087 recommends, and a verified copy otherwise. Nothing is
// ever overwritten.
package recycle

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

// DefaultRetention is the default time a retired file stays in the bin
// (OPN-125).
const DefaultRetention = 7 * 24 * time.Hour

// ErrConflict means the original path is taken, so a restore would overwrite.
var ErrConflict = errors.New("the original path is taken")

// Entry describes one retired file.
type Entry struct {
	RootID string
	// RelPath is the file's path relative to its root before it was retired.
	RelPath string
	// BinPath is the retired file's absolute path in the bin.
	BinPath string
	Size    int64
	// ContentKey identifies the file's content across links: device, inode,
	// size and modification time (06-import.md ContentKey). The download
	// lifecycle matches it against its seeding links (IMP-088).
	ContentKey string
	RetiredAt  time.Time
}

// Retire moves rootPath/rel into the bin at binPath. rootPath and binPath
// must be absolute, canonical and must not overlap.
func Retire(rootPath, rootID, rel, binPath string, now time.Time) (Entry, error) {
	if err := checkPaths(rootPath, rootID, rel, binPath); err != nil {
		return Entry{}, err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return Entry{}, err
	}
	defer root.Close()
	info, err := regularFile(root, rel)
	if err != nil {
		return Entry{}, err
	}
	bin, err := os.OpenRoot(binPath)
	if err != nil {
		return Entry{}, err
	}
	defer bin.Close()
	dir := filepath.Join(rootID, filepath.Dir(rel))
	if err := bin.MkdirAll(dir, 0o755); err != nil {
		return Entry{}, err
	}
	if _, err := regularDir(bin, dir); err != nil {
		return Entry{}, err
	}
	base := filepath.Base(rel)
	stamp := now.UTC().Format("20060102T150405Z")
	for attempt := 0; ; attempt++ {
		name := base
		if attempt > 0 {
			ext := filepath.Ext(base)
			name = strings.TrimSuffix(base, ext) + "." + stamp + ext
			if attempt > 1 {
				name = fmt.Sprintf("%s.%s-%d%s", strings.TrimSuffix(base, ext), stamp, attempt, ext)
			}
		}
		target := filepath.Join(dir, name)
		err := move(root, rel, bin, target, info)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return Entry{}, err
		}
		return Entry{RootID: rootID, RelPath: rel, BinPath: filepath.Join(binPath, target), Size: info.Size(),
			ContentKey: contentKey(info), RetiredAt: now.UTC()}, nil
	}
}

// Restore moves a retired file back to its original path, which must be free.
// It compensates a retire step whose import failed (IMP-047).
func Restore(rootPath string, entry Entry) error {
	binDir, name := filepath.Split(entry.BinPath)
	if !filepath.IsAbs(entry.BinPath) || !local(entry.RelPath) {
		return errors.New("invalid recycle entry")
	}
	bin, err := os.OpenRoot(filepath.Clean(binDir))
	if err != nil {
		return err
	}
	defer bin.Close()
	info, err := regularFile(bin, name)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(entry.RelPath), 0o755); err != nil {
		return err
	}
	if _, err := regularDir(root, filepath.Dir(entry.RelPath)); err != nil {
		return err
	}
	err = move(bin, name, root, entry.RelPath, info)
	if errors.Is(err, fs.ErrExist) {
		return ErrConflict
	}
	return err
}

// Purge deletes a retired file and the bin directories it leaves empty, up to
// the root's directory in the bin. A file that is already gone is purged.
func Purge(binPath string, entry Entry) error {
	rel, err := filepath.Rel(binPath, entry.BinPath)
	if err != nil || !local(rel) || !strings.HasPrefix(rel, entry.RootID+string(os.PathSeparator)) {
		return errors.New("recycle entry is outside the bin")
	}
	bin, err := os.OpenRoot(binPath)
	if err != nil {
		return err
	}
	defer bin.Close()
	if info, err := bin.Lstat(rel); err == nil && !info.Mode().IsRegular() {
		return errors.New("recycle entry is not a regular file")
	}
	if err := bin.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for dir := filepath.Dir(rel); dir != entry.RootID && dir != "."; dir = filepath.Dir(dir) {
		if bin.Remove(dir) != nil {
			break // Not empty, or already gone.
		}
	}
	return nil
}

func checkPaths(rootPath, rootID, rel, binPath string) error {
	if !filepath.IsAbs(rootPath) || !filepath.IsAbs(binPath) || overlapping(rootPath, binPath) {
		return errors.New("the recycle bin must be an absolute path outside the root")
	}
	if rootID == "" || filepath.Base(rootID) != rootID || !local(rootID) || !local(rel) {
		return errors.New("invalid recycle path")
	}
	return nil
}

func local(path string) bool {
	return path != "." && filepath.IsLocal(path) && filepath.Clean(path) == path
}

// Overlapping reports whether one path contains the other.
func overlapping(a, b string) bool {
	return within(a, b) || within(b, a)
}

func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// regularFile requires a regular file reached through real directories.
func regularFile(root *os.Root, rel string) (os.FileInfo, error) {
	if _, err := regularDir(root, filepath.Dir(rel)); err != nil {
		return nil, err
	}
	info, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", rel)
	}
	return info, nil
}

// regularDir requires every component of rel to be a real directory, so a
// link never redirects a move.
func regularDir(root *os.Root, rel string) (os.FileInfo, error) {
	info, err := root.Lstat(".")
	if rel == "." {
		return info, err
	}
	prefix := ""
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		prefix = filepath.Join(prefix, part)
		info, err = root.Lstat(prefix)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s is not a directory", prefix)
		}
	}
	return info, nil
}

// move links from/name to to/target without replacing an existing entry and
// then unlinks the original. Across filesystems it copies to a new file,
// checks the size, syncs it and only then unlinks the original. An existing
// target gives fs.ErrExist.
func move(from *os.Root, name string, to *os.Root, target string, info os.FileInfo) error {
	src := filepath.Join(from.Name(), name)
	dst := filepath.Join(to.Name(), target)
	err := os.Link(src, dst)
	switch {
	case err == nil:
		linked, statErr := to.Lstat(target)
		if statErr != nil || !os.SameFile(info, linked) {
			return errors.Join(errors.New("the retired file changed while it was linked"), statErr)
		}
	case errors.Is(err, fs.ErrExist):
		return fs.ErrExist
	case !linkUnsupported(err):
		return err
	default:
		if err := copyForRecycle(from, name, to, target, info); err != nil {
			return err
		}
	}
	if err := syncRecycleParent(to, target); err != nil {
		return err
	}
	return removeRecycleSource(from, name, info)
}

func copyForRecycle(from *os.Root, name string, to *os.Root, target string, info os.FileInfo) error {
	sum := sha256.Sum256([]byte(name + "\x00" + target))
	stage := filepath.Join(filepath.Dir(target), ".bonnyread-recycle-"+hex.EncodeToString(sum[:16])+".part")
	// Discard only this operation's unpublished partial. An overlapping
	// attempt can lose its private name here, while the source stays intact
	// until a complete bin file has been published.
	if previous, err := to.Lstat(stage); err == nil {
		if !previous.Mode().IsRegular() {
			return ErrConflict
		}
		if err := to.Remove(stage); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	reader, err := from.Open(name)
	if err != nil {
		return err
	}
	defer reader.Close()
	opened, err := reader.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errors.Join(ErrConflict, err)
	}
	writer, err := to.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	staged, err := writer.Stat()
	if err != nil {
		return errors.Join(err, writer.Close())
	}
	defer func() {
		if current, err := to.Lstat(stage); err == nil && os.SameFile(staged, current) {
			_ = to.Remove(stage)
		}
	}()
	hash := sha256.New()
	copied, copyErr := io.Copy(io.MultiWriter(writer, hash), reader)
	if err := errors.Join(copyErr, writer.Sync(), writer.Close()); err != nil || copied != info.Size() {
		return errors.Join(err, fmt.Errorf("copied %d of %d bytes", copied, info.Size()))
	}
	content, err := recycleFingerprint(to, stage)
	if err != nil || content != hex.EncodeToString(hash.Sum(nil)) {
		return errors.Join(ErrConflict, err)
	}
	if err := os.Chtimes(filepath.Join(to.Name(), stage), info.ModTime(), info.ModTime()); err != nil {
		return err
	}
	if err := to.Link(stage, target); err != nil {
		return err
	}
	final, err := to.Lstat(target)
	if err != nil || !os.SameFile(staged, final) {
		return errors.Join(ErrConflict, err)
	}
	return nil
}

func recycleFingerprint(root *os.Root, path string) (string, error) {
	if _, err := regularFile(root, path); err != nil {
		return "", err
	}
	file, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func removeRecycleSource(root *os.Root, name string, expected os.FileInfo) error {
	current, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil || !os.SameFile(current, expected) || current.Size() != expected.Size() || !current.ModTime().Equal(expected.ModTime()) {
		return errors.Join(ErrConflict, err)
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return syncRecycleParent(root, name)
}

func syncRecycleParent(root *os.Root, path string) error {
	dir, err := root.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(placement.SyncDirectory(dir), dir.Close())
}

// Plan picks the bin path of rootPath-relative rel for an import's Clean
// step (06-import.md IMP-044): <bin>/<root id>/<rel>, or with opID before
// the extension when that name is taken. The import journals the result,
// so a replay moves the file to the same place.
func Plan(binPath, rootID, rel, opID string) (string, error) {
	if !filepath.IsAbs(binPath) || rootID == "" || filepath.Base(rootID) != rootID || !local(rootID) || !local(rel) {
		return "", errors.New("invalid recycle path")
	}
	target := filepath.Join(rootID, rel)
	bin, err := os.OpenRoot(binPath)
	if err != nil {
		return "", err
	}
	defer bin.Close()
	if _, err := bin.Lstat(target); errors.Is(err, fs.ErrNotExist) {
		return filepath.Join(binPath, target), nil
	} else if err != nil {
		return "", err
	}
	ext := filepath.Ext(target)
	return filepath.Join(binPath, strings.TrimSuffix(target, ext)+".br-"+opID+ext), nil
}

// Stat returns the size and content key of rootPath/rel.
func Stat(rootPath, rel string) (int64, string, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return 0, "", err
	}
	defer root.Close()
	info, err := regularFile(root, rel)
	if err != nil {
		return 0, "", err
	}
	return info.Size(), contentKey(info), nil
}

// MoveTo moves rootPath/rel to the planned absolute bin path target. It is
// idempotent: a file already moved is left in the bin, and a move that
// stopped halfway is finished or redone from the original.
func MoveTo(rootPath, rel, binPath, target string) error {
	binRel, err := filepath.Rel(binPath, target)
	if !filepath.IsAbs(rootPath) || !filepath.IsAbs(binPath) || overlapping(rootPath, binPath) || err != nil || !local(binRel) || !local(rel) {
		return errors.New("invalid recycle move")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	info, err := regularFile(root, rel)
	bin, binErr := os.OpenRoot(binPath)
	if binErr != nil {
		return binErr
	}
	defer bin.Close()
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := regularFile(bin, binRel); err != nil {
			return fmt.Errorf("the retired file is neither in the root nor in the bin: %w", err)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if moved, err := bin.Lstat(binRel); err == nil {
		if !moved.Mode().IsRegular() || moved.Size() != info.Size() {
			return ErrConflict
		}
		if !os.SameFile(info, moved) {
			source, err := recycleFingerprint(root, rel)
			if err != nil {
				return err
			}
			destination, err := recycleFingerprint(bin, binRel)
			if err != nil || source != destination {
				return errors.Join(ErrConflict, err)
			}
		}
		return removeRecycleSource(root, rel, info)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := bin.MkdirAll(filepath.Dir(binRel), 0o755); err != nil {
		return err
	}
	if _, err := regularDir(bin, filepath.Dir(binRel)); err != nil {
		return err
	}
	return move(root, rel, bin, binRel, info)
}
