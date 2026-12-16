package libraryscan

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"syscall"
	"unicode/utf8"
)

// IgnoreFile is the per-directory ignore file (IMP-008).
const IgnoreFile = ".bonnyreadignore"

const maxIgnoreFile = 64 << 10

// Entry is one regular file found by a walk. Path is root-relative with
// forward slashes.
type Entry struct {
	Path    string
	Size    int64
	MtimeNs int64
	// Key is "device:inode" in hex, the same form as library adoption.
	Key   string
	Class Class
}

// Issue is a path the walk could not inspect.
type Issue struct {
	Path string
	Code string // unreadable_directory, invalid_path_encoding
}

// Listing is the result of a walk.
type Listing struct {
	Entries []Entry
	Issues  []Issue
	// ScopeMissing reports that the requested scope folder does not exist.
	ScopeMissing bool
}

// WalkOptions limits a walk.
type WalkOptions struct {
	// Scope is a root-relative folder; empty or "." walks the whole root.
	Scope string
	// Ignore holds configured globs in gitignore style (IMP-008).
	Ignore []string
}

// Walk lists the regular files under root (or under opts.Scope) without
// following symbolic links and without opening media files. It skips
// hidden entries, NAS metadata folders, working folders (`_UNPACK_`,
// `_FAILED_`, IMP-009) and anything matched by an ignore glob or a
// `.bonnyreadignore` file.
func Walk(ctx context.Context, root *os.Root, opts WalkOptions) (Listing, error) {
	var listing Listing
	scope := cleanScope(opts.Scope)
	if scope != "." {
		info, err := root.Lstat(scope)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			listing.ScopeMissing = true
			return listing, nil
		case err != nil:
			return listing, err
		case !info.IsDir():
			listing.ScopeMissing = true
			return listing, nil
		}
	}
	rules := ignoreRules{}
	for _, pattern := range opts.Ignore {
		rules.add(".", pattern)
	}
	// Ignore files in the scope's ancestors still apply to it.
	if scope != "." {
		parts := strings.Split(scope, "/")
		for i := range parts {
			rules.load(root, path.Join(parts[:i]...))
		}
	}
	fsys := root.FS()
	err := fs.WalkDir(fsys, scope, func(name string, entry fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if entry != nil && entry.IsDir() || name == scope {
				listing.Issues = append(listing.Issues, Issue{Path: name, Code: "unreadable_directory"})
				if name == scope {
					return err
				}
				return fs.SkipDir
			}
			return nil
		}
		base := path.Base(name)
		if name != "." && !utf8.ValidString(base) {
			listing.Issues = append(listing.Issues, Issue{Path: path.Dir(name), Code: "invalid_path_encoding"})
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			if name != scope && (skippedDirectory(base) || rules.match(name, true)) {
				return fs.SkipDir
			}
			rules.load(root, name)
			return nil
		}
		if !entry.Type().IsRegular() || strings.HasPrefix(base, ".") || rules.match(name, false) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			// Removed between the directory read and the stat.
			return nil
		}
		listing.Entries = append(listing.Entries, entryOf(name, info))
		return nil
	})
	if err != nil {
		return listing, err
	}
	return listing, nil
}

// Stat returns the entry for one root-relative path, or ok=false when no
// regular file exists there (a light scan, IMP-081).
func Stat(root *os.Root, name string) (Entry, bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return Entry{}, false, nil
	}
	if err != nil {
		return Entry{}, false, err
	}
	if !info.Mode().IsRegular() {
		return Entry{}, false, nil
	}
	return entryOf(name, info), true, nil
}

func entryOf(name string, info fs.FileInfo) Entry {
	entry := Entry{Path: name, Size: info.Size(), MtimeNs: info.ModTime().UnixNano(), Class: Classify(path.Base(name))}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		entry.Key = fmt.Sprintf("%x:%x", stat.Dev, stat.Ino)
	}
	return entry
}

func cleanScope(scope string) string {
	scope = path.Clean("/" + strings.ReplaceAll(scope, "\\", "/"))
	if scope == "/" {
		return "."
	}
	return strings.TrimPrefix(scope, "/")
}

func skippedDirectory(name string) bool {
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_UNPACK_") || strings.HasPrefix(name, "_FAILED_") {
		return true
	}
	switch strings.ToLower(name) {
	case "@eadir", "#recycle", "$recycle.bin", "lost+found", "#snapshot":
		return true
	}
	return false
}

// ignoreRules are gitignore-style globs scoped to the directory that
// declared them. Negation is not supported.
type ignoreRules map[string][]string

func (rules ignoreRules) load(root *os.Root, dir string) {
	if dir == "" {
		dir = "."
	}
	if _, done := rules[dir+"\x00"]; done {
		return
	}
	rules[dir+"\x00"] = nil
	file, err := root.Open(path.Join(dir, IgnoreFile))
	if err != nil {
		return
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return
	}
	scanner := bufio.NewScanner(io.LimitReader(file, maxIgnoreFile))
	for scanner.Scan() {
		rules.add(dir, scanner.Text())
	}
}

func (rules ignoreRules) add(dir, pattern string) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || strings.HasPrefix(pattern, "#") || strings.HasPrefix(pattern, "!") {
		return
	}
	rules[dir] = append(rules[dir], pattern)
}

func (rules ignoreRules) match(name string, dir bool) bool {
	for scope, patterns := range rules {
		if strings.HasSuffix(scope, "\x00") {
			continue
		}
		relative := name
		if scope != "." {
			var ok bool
			if relative, ok = strings.CutPrefix(name, scope+"/"); !ok {
				continue
			}
		}
		for _, pattern := range patterns {
			if matchIgnore(pattern, relative, dir) {
				return true
			}
		}
	}
	return false
}

func matchIgnore(pattern, relative string, dir bool) bool {
	dirOnly := strings.HasSuffix(pattern, "/")
	pattern = strings.TrimSuffix(pattern, "/")
	if dirOnly && !dir {
		return false
	}
	if anchored := strings.Contains(pattern, "/"); anchored {
		ok, _ := path.Match(strings.TrimPrefix(pattern, "/"), relative)
		return ok
	}
	ok, _ := path.Match(pattern, path.Base(relative))
	return ok
}
