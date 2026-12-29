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
}

// Report counts one run.
type Report struct {
	Quarantined, Purged           int
	QuarantinedBytes, PurgedBytes int64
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
	for _, root := range roots {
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
			if entry.Type()&fs.ModeSymlink != 0 || excluded(o.Excludes, entry.Name()) || isClaimed(claimed, path) {
				continue
			}
			size, newest, err := measure(path)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if o.Now.Sub(newest) < o.MinAge {
				continue
			}
			target, err := move(path, quarantine, o.Now)
			if err != nil {
				failures = append(failures, fmt.Errorf("quarantine %q: %w", path, err))
				continue
			}
			slog.Info("Quarantined orphaned download data", "path", path, "quarantine", target, "bytes", size)
			report.Quarantined++
			report.QuarantinedBytes += size
		}
	}
	if err := purge(ctx, quarantine, claimed, o, &report); err != nil {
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

// move takes path into a new quarantine slot, so equal names never collide,
// and copies then deletes across devices.
func move(path, quarantine string, now time.Time) (string, error) {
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

// purge deletes the quarantine slots older than PurgeAfter. Anything else in
// the quarantine directory is left alone.
func purge(ctx context.Context, quarantine string, claimed []string, o OrphanOptions, report *Report) error {
	entries, err := os.ReadDir(quarantine)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		match := quarantineSlot.FindStringSubmatch(entry.Name())
		if match == nil || !entry.IsDir() {
			continue
		}
		arrived, err := strconv.ParseInt(match[1], 10, 64)
		if err != nil || o.Now.Sub(time.Unix(arrived, 0)) < o.PurgeAfter {
			continue
		}
		path := filepath.Join(quarantine, entry.Name())
		if claimedInside(claimed, path) {
			continue
		}
		size, _, err := measure(path)
		if err == nil {
			err = os.RemoveAll(path)
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("purge %q: %w", path, err))
			continue
		}
		report.Purged++
		report.PurgedBytes += size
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
