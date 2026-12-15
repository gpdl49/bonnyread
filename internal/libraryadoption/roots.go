// Package libraryadoption discovers existing movies without changing their files.
// A folder with one movie owns all its subtitle, NFO and image sidecars,
// including those directly inside Subs and Subtitles. Samples, trailers and
// extras are excluded from the movie count. With several movies, the longest
// unique matching video stem owns a sidecar, and entries without an owner
// are reported as unassociated_sidecar. Subtitle suffixes carry a language
// tag and optional forced and HI/SDH flags in either case. All associations
// stay within the same folder and read-only root, with symlinks skipped.
package libraryadoption

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/gpdl49/bonnyread/internal/placement"
)

type inode struct {
	device uint64
	number uint64
}

func identity(info fs.FileInfo) inode {
	stat := info.Sys().(*syscall.Stat_t)
	return inode{uint64(stat.Dev), uint64(stat.Ino)}
}

type directory struct {
	path           string
	id             string
	key            inode
	marker         uuid.UUID
	legacyUnmarked bool
}

type Library struct {
	roots     []directory
	protected []string
}

var errAlias = errors.New("directory overlaps a protected or configured root")

// Open checks the read-only trees before the app opens its writable state.
func Open(ctx context.Context, roots []string, protected ...string) (*Library, error) {
	lib := &Library{}
	if len(roots) == 0 {
		return lib, nil
	}
	for _, path := range protected {
		canonical, err := resolveFuturePath(path)
		if err != nil {
			return nil, fmt.Errorf("resolve protected path: %w", err)
		}
		lib.protected = append(lib.protected, canonical)
	}
	for _, path := range roots {
		if !filepath.IsAbs(path) || path != filepath.Clean(path) || filepath.Dir(path) == path {
			return nil, errors.New("adoption roots must be normalized absolute directory paths")
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("resolve adoption root: %w", err)
		}
		if canonical != path {
			return nil, errors.New("adoption roots cannot contain symlinks")
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("inspect adoption root: %w", err)
		}
		if !info.IsDir() {
			return nil, errors.New("adoption root must be a directory")
		}
		for _, prior := range lib.roots {
			if overlaps(path, prior.path) || prior.key == identity(info) {
				return nil, errAlias
			}
		}
		for _, other := range lib.protected {
			if overlaps(path, other) {
				return nil, errAlias
			}
		}
		lib.roots = append(lib.roots, directory{path: path, id: LegacyRootID(path), key: identity(info)})
	}

	// Check both directions. A bind-mounted subtree may have a disjoint
	// spelling and match an interior directory on the other tree.
	blocked, err := lib.protectedInodes(ctx, false)
	if err != nil {
		return nil, err
	}
	for _, configured := range lib.roots {
		opened, err := configured.open()
		if err != nil {
			return nil, err
		}
		err = walkInodes(ctx, opened, false, true, func(_ string, info fs.FileInfo) error {
			key := identity(info)
			if blocked[key] {
				return errAlias
			}
			blocked[key] = true
			return nil
		})
		opened.Close()
		if err != nil {
			return nil, err
		}
	}
	return lib, nil
}

// LegacyRootID matches the ID persisted with adoptions before RootFolder.
func LegacyRootID(path string) string {
	digest := sha256.Sum256([]byte(path))
	return fmt.Sprintf("%x", digest[:16])
}

type RegisteredRoot struct {
	Path, ID       string
	Marker         uuid.UUID
	LegacyUnmarked bool
}

// WithRegisteredRoots uses catalog IDs and mount markers for scans. Keep the
// original inode pin for a legacy unmarked root across configuration changes.
func (lib *Library) WithRegisteredRoots(roots []RegisteredRoot, protected []string) *Library {
	next := &Library{protected: protected}
	for _, root := range roots {
		configured := directory{path: root.Path, id: root.ID, marker: root.Marker, legacyUnmarked: root.LegacyUnmarked}
		if root.LegacyUnmarked {
			if info, err := os.Lstat(root.Path); err == nil && info.IsDir() {
				configured.key = identity(info)
			}
			if lib != nil {
				for _, prior := range lib.roots {
					if prior.id == root.ID && prior.path == root.Path {
						configured.key = prior.key
						break
					}
				}
			}
		}
		next.roots = append(next.roots, configured)
	}
	return next
}

func (configured directory) checkMarker(root *os.Root) error {
	if configured.marker == uuid.Nil {
		return nil
	}
	err := placement.VerifyMarker(root, configured.marker)
	if configured.legacyUnmarked && errors.Is(err, placement.ErrRootMarkerMissing) {
		return nil
	}
	return err
}

func overlaps(a, b string) bool {
	return contains(a, b) || contains(b, a)
}

func contains(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(relative)
}

func resolveFuturePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	existing := absolute
	for {
		resolved, err := filepath.EvalSymlinks(existing)
		if err == nil {
			tail, err := filepath.Rel(existing, absolute)
			return filepath.Join(resolved, tail), err
		}
		// A dangling symlink cannot safely stand in for an absent directory.
		if _, statErr := os.Lstat(existing); !errors.Is(statErr, fs.ErrNotExist) || existing == filepath.Dir(existing) {
			return "", err
		}
		existing = filepath.Dir(existing)
	}
}

func (configured directory) open() (*os.Root, error) {
	canonical, err := filepath.EvalSymlinks(configured.path)
	if err != nil || canonical != configured.path {
		return nil, errors.New("adoption root is unavailable or changed")
	}
	root, err := os.OpenRoot(configured.path)
	if err != nil {
		return nil, err
	}
	info, err := root.Stat(".")
	if err != nil || (configured.marker == uuid.Nil || configured.legacyUnmarked) && identity(info) != configured.key {
		root.Close()
		return nil, errors.New("adoption root is unavailable or changed")
	}
	return root, nil
}

func (lib *Library) protectedInodes(ctx context.Context, includeFiles bool) (map[inode]bool, error) {
	blocked := make(map[inode]bool)
	for _, path := range lib.protected {
		canonical, err := resolveFuturePath(path)
		if err != nil {
			return nil, err
		}
		for _, root := range lib.roots {
			if overlaps(canonical, root.path) {
				return nil, errAlias
			}
		}
		opened, err := os.OpenRoot(canonical)
		if errors.Is(err, fs.ErrNotExist) {
			// Store startup may create a missing state directory. Check the
			// inode where creation would begin, including alternate mounts.
			parent, err := nearestDirectory(filepath.Dir(canonical))
			if err != nil {
				return nil, err
			}
			blocked[identity(parent)] = true
			continue
		}
		if err != nil {
			return nil, err
		}
		err = walkInodes(ctx, opened, includeFiles, false, func(_ string, info fs.FileInfo) error {
			blocked[identity(info)] = true
			return nil
		})
		opened.Close()
		if err != nil {
			return nil, err
		}
	}
	return blocked, nil
}

func walkInodes(ctx context.Context, root *os.Root, includeFiles, allowUnreadable bool, visit func(string, fs.FileInfo) error) error {
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, fs.ErrNotExist) || (allowUnreadable && errors.Is(err, fs.ErrPermission)) {
			return nil
		}
		if err != nil {
			return err
		}
		if !entry.IsDir() && !(includeFiles && entry.Type().IsRegular()) {
			return nil
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return visit(path, info)
	})
}

// openDirectory uses one component per hop and compares the opened inode with
// the directory entry. Each child remains anchored to its opened os.Root.
func openDirectory(parent *os.Root, name string) (*os.Root, error) {
	before, err := parent.Lstat(name)
	if err != nil || !before.IsDir() {
		return nil, errors.New("path is not a real directory")
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	after, err := child.Stat(".")
	current, currentErr := parent.Lstat(name)
	if err != nil || currentErr != nil || !os.SameFile(before, after) || !os.SameFile(before, current) {
		child.Close()
		return nil, errors.New("directory changed during open")
	}
	return child, nil
}

func openRegular(root *os.Root, name string, blocked map[inode]bool) (*os.File, unix.Stat_t, error) {
	var stat unix.Stat_t
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return nil, stat, errors.New("path is not a regular file")
	}
	if blocked[identity(before)] || before.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, stat, errAlias
	}
	// A mode with no read bits is ineligible even when the process can
	// override discretionary access controls.
	if before.Mode().Perm()&0444 == 0 {
		return nil, stat, fs.ErrPermission
	}
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, stat, err
	}
	after, err := file.Stat()
	if err != nil || !os.SameFile(before, after) || unix.Fstat(int(file.Fd()), &stat) != nil || stat.Nlink != 1 {
		file.Close()
		return nil, stat, errors.New("file changed during open")
	}
	return file, stat, nil
}

// CheckWrite checks an explicit output against the adoption trees before a
// caller enters a writable workflow, including a destination from an old job.
func (lib *Library) CheckWrite(ctx context.Context, path string) error {
	if lib == nil || len(lib.roots) == 0 {
		return nil
	}
	canonical, err := resolveFuturePath(path)
	if err != nil {
		return err
	}
	target, err := os.Stat(canonical)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	blocked := make(map[inode]bool)
	if target != nil {
		blocked[identity(target)] = true
	}
	parent, err := nearestDirectory(filepath.Dir(canonical))
	if err != nil {
		return err
	}
	blocked[identity(parent)] = true
	for _, configured := range lib.roots {
		if contains(configured.path, canonical) {
			return errAlias
		}
		root, err := configured.open()
		if err != nil {
			return err
		}
		err = walkInodes(ctx, root, target != nil, false, func(_ string, info fs.FileInfo) error {
			if blocked[identity(info)] {
				return errAlias
			}
			return nil
		})
		root.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func nearestDirectory(path string) (fs.FileInfo, error) {
	for {
		info, err := os.Stat(path)
		if err == nil {
			if !info.IsDir() {
				return nil, errors.New("output ancestor is not a directory")
			}
			return info, nil
		}
		parent := filepath.Dir(path)
		if !errors.Is(err, fs.ErrNotExist) || parent == path {
			return nil, err
		}
		path = parent
	}
}
