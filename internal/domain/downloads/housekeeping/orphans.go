// Package housekeeping cleans up download data nothing owns any more
// (05-downloads §15): orphaned entries under the download roots (DLD-106,
// DLD-107), staging directories (DLD-108) and old Download history
// (DLD-109).
package housekeeping

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

// Defaults of DLD-106 and DLD-108.
const (
	DefaultMinAge     = 24 * time.Hour
	DefaultPurgeAfter = 7 * 24 * time.Hour
	DefaultStagingAge = time.Hour
)

// DefaultExcludes are entry names an orphan run leaves alone: hidden entries
// and the directories filesystems and NAS systems add.
func DefaultExcludes() []string { return []string{".*", "lost+found", "@eaDir", "#recycle"} }

var (
	// ErrIncomplete means a client listing failed or may have dropped items,
	// so nothing may be judged absent (DLD-020, DLD-107).
	ErrIncomplete = errors.New("a download client listing is not complete")
	// ErrLibraryOverlap refuses a scan or quarantine directory that overlaps
	// a library root (DLD-107).
	ErrLibraryOverlap = errors.New("a download cleanup directory overlaps a library root")
)

// ClientPaths returns the content paths of every listed item (DLD-106). It
// fails with ErrIncomplete unless every snapshot is OK and complete.
func ClientPaths(snapshots ...dlclient.Snapshot) ([]string, error) {
	var paths []string
	for _, snapshot := range snapshots {
		if !snapshot.OK || !snapshot.Complete {
			return nil, ErrIncomplete
		}
		for _, item := range snapshot.Items {
			if item.OutputPath != "" {
				paths = append(paths, item.OutputPath)
			}
		}
	}
	return paths, nil
}

// OrphanOptions configures one orphan run. Every path is absolute.
type OrphanOptions struct {
	// Roots are the directories whose top-level entries are candidates.
	Roots []string
	// Claimed are paths in use. An entry that is, holds or lies under one
	// stays.
	Claimed []string
	// Libraries are the library roots. Nothing overlapping one is touched.
	Libraries []string
	// Excludes are globs matched against an entry's name.
	Excludes []string
	// QuarantineDir receives orphans. It must not overlap a scan root.
	QuarantineDir string
	// MinAge is how long nothing in an entry may have changed before it is
	// quarantined, and PurgeAfter how long it then stays in quarantine. Zero
	// means the default.
	MinAge, PurgeAfter time.Duration
	Now                time.Time
	Identify           func(context.Context, string) (Candidate, error)
	PurgeClaims        func(context.Context) ([]string, error)
	CanPurge           func(context.Context, string) (bool, error)
}

// Candidate supplies positive provenance and a fresh claim check for a path.
type Candidate struct {
	Identified bool
	Since      time.Time
	Check      func(context.Context) (bool, error)
}

type Unidentified struct {
	Entries int
	Bytes   int64
}

// Report counts one run.
type Report struct {
	Quarantined, Purged           int
	QuarantinedBytes, PurgedBytes int64
	Unidentified                  map[string]Unidentified
}

// CleanOrphans moves unclaimed entries older than MinAge to the quarantine
// directory and deletes entries quarantined longer than PurgeAfter
// (DLD-106). Symlinked and excluded entries are skipped (DLD-107). A failure
// on one entry does not stop the others; the errors are returned together.
func CleanOrphans(ctx context.Context, o OrphanOptions) (Report, error) {
	var report Report
	if o.MinAge <= 0 {
		o.MinAge = DefaultMinAge
	}
	if o.PurgeAfter <= 0 {
		o.PurgeAfter = DefaultPurgeAfter
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	for _, pattern := range o.Excludes {
		if _, err := filepath.Match(pattern, ""); err != nil {
			return report, fmt.Errorf("exclude glob %q: %w", pattern, err)
		}
	}
	// Validate every directory before the first change.
	quarantine, err := safeDirectory(o.QuarantineDir, o.Libraries)
	if err != nil {
		return report, err
	}
	roots := make([]string, 0, len(o.Roots))
	for _, root := range o.Roots {
		resolved, err := safeDirectory(root, o.Libraries)
		if err != nil {
			return report, err
		}
		if placement.OverlappingRoots(resolved, quarantine) {
			return report, fmt.Errorf("the quarantine directory %q overlaps the scan root %q", quarantine, resolved)
		}
		roots = append(roots, resolved)
	}
	claimed := resolveAll(o.Claimed)

	var failures []error
	type pendingEntry struct {
		path  string
		tree  measuredTree
		check func(context.Context) (bool, error)
	}
	var pending []pendingEntry
	if o.Identify != nil {
		report.Unidentified = make(map[string]Unidentified, len(roots))
	}
	for _, root := range roots {
		if o.Identify != nil {
			report.Unidentified[root] = Unidentified{}
		}
		entries, err := os.ReadDir(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return report, errors.Join(append(failures, err)...)
			}
			path := filepath.Join(root, entry.Name())
			var candidate Candidate
			if o.Identify != nil {
				candidate, err = o.Identify(ctx, path)
				if err != nil {
					return report, err
				}
				if !candidate.Identified {
					size, _, err := measure(path)
					if err != nil {
						failures = append(failures, err)
						continue
					}
					unknown := report.Unidentified[root]
					unknown.Entries++
					unknown.Bytes += size
					report.Unidentified[root] = unknown
					continue
				}
			}
			if entry.Type()&fs.ModeSymlink != 0 || excluded(o.Excludes, entry.Name()) || isClaimed(claimed, path) {
				continue
			}
			if o.Identify != nil && (!entry.IsDir() || candidate.Check == nil) {
				continue
			}
			tree, err := scanTree(path)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			newest := maxTime(tree.newest, candidate.Since)
			if o.Identify != nil {
				newest = maxTime(newest, tree.changedAt)
			}
			if o.Now.Sub(newest) < o.MinAge || o.Identify != nil && tree.protected {
				continue
			}
			if candidate.Check != nil {
				clear, err := candidate.Check(ctx)
				if err != nil {
					return report, err
				}
				if !clear {
					continue
				}
			}
			pending = append(pending, pendingEntry{path: path, tree: tree, check: candidate.Check})
		}
	}

	slots, err := expiredSlots(quarantine, o.Now, o.PurgeAfter)
	if err != nil {
		return report, err
	}
	// Resolve symlink claims before moving anything. Library hardlinks and
	// unreadable link-count metadata are also excluded by scanTree.
	if o.Identify != nil && (len(pending) > 0 || len(slots) > 0) {
		links, err := symlinkClaims(ctx, append(append([]string{}, roots...), o.Libraries...))
		if err != nil {
			return report, err
		}
		claimed = append(claimed, links...)
	}
	for _, entry := range pending {
		if err := ctx.Err(); err != nil {
			return report, errors.Join(append(failures, err)...)
		}
		if isClaimed(claimed, entry.path) {
			continue
		}
		if entry.check != nil {
			clear, err := entry.check(ctx)
			if err != nil {
				return report, err
			}
			if !clear {
				continue
			}
		}
		target, err := move(entry.path, quarantine, o.Now, func() bool {
			current, err := scanTree(entry.path)
			return err == nil && entry.tree.same(current) && (o.Identify == nil || !current.protected)
		}, o.Identify == nil)
		if err != nil {
			failures = append(failures, fmt.Errorf("quarantine %q: %w", entry.path, err))
			continue
		}
		if target != "" {
			slog.Info("Quarantined orphaned download data", "path", entry.path, "quarantine", target, "bytes", entry.tree.size)
			report.Quarantined++
			report.QuarantinedBytes += entry.tree.size
		}
	}
	if o.PurgeClaims != nil && len(slots) > 0 {
		paths, err := o.PurgeClaims(ctx)
		if err != nil {
			return report, err
		}
		claimed = append(claimed, resolveAll(paths)...)
	}
	if err := purge(ctx, quarantine, slots, claimed, o, &report); err != nil {
		failures = append(failures, err)
	}
	return report, errors.Join(failures...)
}

// safeDirectory resolves a configured directory and refuses one that
// overlaps a library root, by name or after following symlinks.
func safeDirectory(path string, libraries []string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("download cleanup directory %q is not absolute", path)
	}
	resolved := resolve(path)
	for _, library := range libraries {
		if placement.OverlappingRoots(path, library) || placement.OverlappingRoots(resolved, resolve(library)) {
			return "", fmt.Errorf("%w: %q and %q", ErrLibraryOverlap, path, library)
		}
	}
	if resolved != filepath.Clean(path) {
		return "", fmt.Errorf("download cleanup directory %q traverses a symlink", path)
	}
	return resolved, nil
}

// resolve follows the symlinks of the longest existing prefix of path.
func resolve(path string) string {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolve(parent), filepath.Base(path))
}

// resolveAll keeps both the given and the resolved form of each claim.
func resolveAll(paths []string) []string {
	var out []string
	for _, path := range paths {
		if !filepath.IsAbs(path) {
			continue
		}
		out = append(out, filepath.Clean(path))
		if resolved := resolve(path); resolved != filepath.Clean(path) {
			out = append(out, resolved)
		}
	}
	return out
}

// PathClaimed checks the given path against both literal and resolved claims.
func PathClaimed(paths []string, path string) bool { return isClaimed(resolveAll(paths), path) }

func isClaimed(claimed []string, entry string) bool {
	for _, path := range claimed {
		if placement.OverlappingRoots(path, entry) {
			return true
		}
	}
	return false
}

func excluded(patterns []string, name string) bool {
	for _, pattern := range patterns {
		if match, _ := filepath.Match(pattern, name); match {
			return true
		}
	}
	return false
}

// measure returns the bytes of the regular files at path and the latest
// modification anywhere in it. It does not follow symlinks.
func measure(path string) (size int64, newest time.Time, err error) {
	err = filepath.WalkDir(path, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			size += info.Size()
		}
		if info.ModTime().After(newest) {
			newest = info.ModTime()
		}
		return nil
	})
	return size, newest, err
}

// A quarantined entry sits alone in a directory named for the time it
// arrived. The entry's own times are left alone: it may share its inodes
// with a library file.
var quarantineSlot = regexp.MustCompile(`^orphan-([0-9]+)-[0-9]+$`)

// rename is os.Rename; tests replace it to force the cross-device copy.
var rename = os.Rename

// move reserves an empty slot. A process interruption on either side of the
// rename leaves the full entry at the source or in the slot.
func move(path, quarantine string, now time.Time, unchanged func() bool, allowCopy bool) (string, error) {
	if !allowCopy {
		return moveIdentified(path, quarantine, now, unchanged)
	}
	if err := os.MkdirAll(quarantine, 0o750); err != nil {
		return "", err
	}
	slot := ""
	for n := 0; slot == ""; n++ {
		candidate := filepath.Join(quarantine, fmt.Sprintf("orphan-%d-%d", now.Unix(), n))
		switch err := os.Mkdir(candidate, 0o750); {
		case err == nil:
			slot = candidate
		case !errors.Is(err, fs.ErrExist):
			return "", err
		}
	}
	target := filepath.Join(slot, filepath.Base(path))
	if !unchanged() || resolve(filepath.Dir(path)) != filepath.Dir(path) || resolve(slot) != slot {
		return "", os.Remove(slot)
	}
	err := rename(path, target)
	if errors.Is(err, syscall.EXDEV) {
		if err = copyTree(path, target); err == nil {
			// The copy is complete; a failed removal leaves the rest of the
			// source for the next run.
			return target, os.RemoveAll(path)
		}
	}
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(slot))
	}
	return target, nil
}

var renameIdentified = (*os.Root).Rename

func moveIdentified(path, quarantine string, now time.Time, unchanged func() bool) (string, error) {
	base := filepath.Dir(filepath.Dir(path))
	source, err := filepath.Rel(base, path)
	if err != nil || !filepath.IsLocal(source) {
		return "", fmt.Errorf("invalid identified cleanup path %q", path)
	}
	destination, err := filepath.Rel(base, quarantine)
	if err != nil || !filepath.IsLocal(destination) {
		return "", fmt.Errorf("quarantine %q is outside the download root", quarantine)
	}
	if resolve(base) != base || resolve(quarantine) != quarantine {
		return "", errors.New("download or quarantine root changed before move")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return "", err
	}
	defer root.Close()
	if err := root.MkdirAll(destination, 0o750); err != nil {
		return "", err
	}
	for n := 0; ; n++ {
		slot := filepath.Join(destination, fmt.Sprintf("orphan-%d-%d", now.Unix(), n))
		if err := root.Mkdir(slot, 0o750); errors.Is(err, fs.ErrExist) {
			continue
		} else if err != nil {
			return "", err
		}
		target := filepath.Join(slot, filepath.Base(source))
		if resolve(filepath.Dir(path)) != filepath.Dir(path) || resolve(filepath.Join(base, slot)) != filepath.Join(base, slot) || !unchanged() {
			return "", root.Remove(slot)
		}
		if err := renameIdentified(root, source, target); err != nil {
			return "", errors.Join(err, root.Remove(slot))
		}
		return filepath.Join(base, target), nil
	}
}

// copyTree copies directories, regular files and symlinks, as links.
func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		to := filepath.Join(target, relative)
		switch kind := entry.Type(); {
		case kind.IsDir():
			return os.Mkdir(to, 0o750)
		case kind&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, to)
		case kind.IsRegular():
			return copyFile(path, to)
		default:
			return fmt.Errorf("cannot copy the special file %q", path)
		}
	})
}

func copyFile(source, target string) (err error) {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

func expiredSlots(quarantine string, now time.Time, retention time.Duration) ([]string, error) {
	entries, err := os.ReadDir(quarantine)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var slots []string
	for _, entry := range entries {
		match := quarantineSlot.FindStringSubmatch(entry.Name())
		if match == nil || !entry.IsDir() {
			continue
		}
		arrived, err := strconv.ParseInt(match[1], 10, 64)
		if err == nil && now.Sub(time.Unix(arrived, 0)) >= retention {
			slots = append(slots, entry.Name())
		}
	}
	return slots, nil
}

// purge deletes only expired slots that still have no claims.
func purge(ctx context.Context, quarantine string, slots, claimed []string, o OrphanOptions, report *Report) error {
	var failures []error
	for _, slot := range slots {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		path := filepath.Join(quarantine, slot)
		if claimedInside(claimed, path) || resolve(path) != path {
			continue
		}
		tree, err := scanTree(path)
		if o.Identify != nil && (tree.protected || isClaimed(claimed, path) ||
			o.Now.Sub(maxTime(tree.newest, tree.changedAt)) < o.PurgeAfter) {
			continue
		}
		if err == nil && o.CanPurge != nil {
			clear, checkErr := o.CanPurge(ctx, path)
			if checkErr != nil {
				return errors.Join(append(failures, checkErr)...)
			}
			if !clear {
				continue
			}
		}
		if err == nil && o.Identify != nil {
			var root *os.Root
			root, err = os.OpenRoot(quarantine)
			if err == nil {
				current, checkErr := scanTree(path)
				if checkErr == nil && !current.protected && tree.same(current) && resolve(path) == path {
					err = root.RemoveAll(slot)
				} else {
					root.Close()
					continue
				}
				root.Close()
			}
		} else if err == nil {
			err = os.RemoveAll(path)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("purge %q: %w", path, err))
			continue
		}
		report.Purged++
		report.PurgedBytes += tree.size
	}
	return errors.Join(failures...)
}

// claimedInside reports a claim on the slot or something in it. A claim on a
// parent of the quarantine does not keep it.
func claimedInside(claimed []string, slot string) bool {
	for _, path := range claimed {
		if path == slot || strings.HasPrefix(path, slot+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
