package libraryadoption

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
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const maxSidecar = 1 << 20

type Extra struct {
	Path            string
	Kind            string
	Managed         bool
	Language        string
	Forced          bool
	HearingImpaired bool
}

type Candidate struct {
	ID          string
	RootID      string
	Path        string
	Folder      string
	FileKey     string
	Size        int64
	Title       string
	Year        int
	Slot        string
	Match       string
	ExternalIDs []string
	Extras      []Extra
}

type Issue struct {
	RootID string
	Path   string
	Code   string
}

type Result struct {
	Candidates []Candidate
	Issues     []Issue
}

func (lib *Library) Scan(ctx context.Context) (Result, error) {
	var result Result
	if lib == nil || len(lib.roots) == 0 {
		return result, nil
	}
	blocked, err := lib.protectedInodes(ctx, true)
	if err != nil {
		return result, fmt.Errorf("verify excluded roots: %w", err)
	}
	for _, config := range lib.roots {
		root, err := config.open()
		if err != nil {
			result.issue(config.id, ".", "root_unavailable")
			continue
		}
		if err := config.checkMarker(root); err != nil {
			root.Close()
			result.issue(config.id, ".", "platform.root_unavailable")
			continue
		}
		err = result.scanDirectory(ctx, config, root, ".", blocked)
		root.Close()
		if err != nil {
			return result, err
		}
	}
	slices.SortFunc(result.Candidates, func(a, b Candidate) int {
		return strings.Compare(a.RootID+"/"+a.Path, b.RootID+"/"+b.Path)
	})
	return result, nil
}

func (result *Result) issue(rootID, path, code string) {
	result.Issues = append(result.Issues, Issue{RootID: rootID, Path: filepath.ToSlash(path), Code: code})
}

func (result *Result) scanDirectory(ctx context.Context, config directory, root *os.Root, relative string, blocked map[inode]bool) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	info, err := root.Stat(".")
	if err != nil {
		result.issue(config.id, relative, "unreadable_directory")
		return nil
	}
	key := identity(info)
	if blocked[key] {
		result.issue(config.id, relative, "excluded_alias")
		return nil
	}
	blocked[key] = true
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		result.issue(config.id, relative, "unreadable_directory")
		return nil
	}
	if err := result.scanMovies(ctx, config, root, relative, entries, "", blocked); err != nil {
		return err
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := entry.Name()
		path := filepath.Join(relative, name)
		switch {
		case !utf8.ValidString(name):
			result.issue(config.id, relative, "invalid_path_encoding")
		case entry.Type()&os.ModeSymlink != 0:
			result.issue(config.id, path, "symlink")
		case entry.IsDir():
			if strings.HasPrefix(name, ".") || auxiliary(name) || subtitleDirectory(name) {
				continue
			}
			child, err := openDirectory(root, name)
			if err != nil {
				result.issue(config.id, path, "unreadable_directory")
				continue
			}
			err = result.scanDirectory(ctx, config, child, path, blocked)
			child.Close()
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func movieVideo(name string) bool {
	if strings.HasPrefix(name, ".") || !utf8.ValidString(name) {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".mpg", ".mpeg", ".ts", ".webm":
		stem := strings.TrimSuffix(name, filepath.Ext(name))
		stem = strings.TrimRight(stem, " ])")
		last := strings.LastIndexAny(stem, " ._-([")
		return !auxiliary(stem[last+1:])
	default:
		return false
	}
}

func (result *Result) inspect(config directory, root *os.Root, relative, name string, sidecars []sidecar, single bool, blocked map[inode]bool) {
	path := filepath.Join(relative, name)
	file, stat, err := openRegular(root, name, blocked)
	if err != nil {
		code := "unreadable_file"
		if errors.Is(err, errAlias) {
			code = "excluded_alias"
		}
		result.issue(config.id, path, code)
		return
	}
	defer file.Close()
	// A successful open alone doesn't establish that the filesystem can
	// supply data (for example, for an offline file on a network share).
	var sample [1]byte
	if _, err := file.Read(sample[:]); err != nil && !(errors.Is(err, io.EOF) && stat.Size == 0) {
		result.issue(config.id, path, "unreadable_file")
		return
	}
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	title, year := filenameTitle(stem)
	if year == 0 && relative != "." && single {
		folderTitle, folderYear := filenameTitle(filepath.Base(relative))
		if folderYear != 0 {
			title, year = folderTitle, folderYear
		}
	}
	candidate := Candidate{
		RootID: config.id, Path: filepath.ToSlash(path), Folder: filepath.Join(config.path, relative),
		FileKey: fmt.Sprintf("%x:%x", stat.Dev, stat.Ino), Size: stat.Size, Slot: defaultSlot(stem),
	}
	hash := sha256.New()
	folderInfo, err := root.Stat(".")
	if err != nil {
		result.issue(config.id, path, "unreadable_directory")
		return
	}
	fmt.Fprintf(hash, "%q\n%q\n%q\n%v\n", config.id, candidate.Path, stamp(stat), identity(folderInfo))
	var meta, plex metadata
	for _, side := range sidecars {
		sideName := filepath.Base(side.path)
		file, sideStat, err := openRegular(side.root, sideName, blocked)
		sidePath := filepath.Join(relative, side.path)
		if err != nil {
			result.issue(config.id, sidePath, "unreadable_sidecar")
			// Do not silently downgrade a candidate by dropping a sidecar.
			return
		}
		var data []byte
		if side.kind == "nfo" || side.kind == "" {
			data, err = io.ReadAll(io.LimitReader(file, maxSidecar+1))
		}
		stable := unchanged(side.root, sideName, file, sideStat) && side.stillInFolder(root)
		file.Close()
		if err != nil || len(data) > maxSidecar || !stable {
			result.issue(config.id, sidePath, "unreadable_sidecar")
			return
		}
		fmt.Fprintf(hash, "%q\n%q\n%x\n", filepath.ToSlash(side.path), stamp(sideStat), sha256.Sum256(data))
		if side.kind != "" {
			extra := Extra{Path: filepath.ToSlash(sidePath), Kind: side.kind, Managed: side.kind == "subtitle"}
			if extra.Managed {
				extra.Language, extra.Forced, extra.HearingImpaired = subtitleTags(stem, sideName)
			}
			candidate.Extras = append(candidate.Extras, extra)
		}
		switch side.kind {
		case "nfo":
			hints, err := readNFO(data)
			if err != nil {
				result.issue(config.id, sidePath, "invalid_metadata")
			} else {
				meta.merge(hints)
			}
		case "":
			plex = readPlexMatch(data)
		}
	}
	meta.merge(plex)
	if len(meta.ids) == 0 {
		switch strings.ToLower(filepath.Ext(name)) {
		case ".mp4", ".m4v", ".mov":
			meta.merge(metadata{ids: mp4IDs(file, stat.Size)})
		}
	}
	if !unchanged(root, name, file, stat) {
		result.issue(config.id, path, "file_changed")
		return
	}
	if meta.title != "" {
		title = meta.title
	}
	if meta.year != 0 {
		year = meta.year
	}
	candidate.Title, candidate.Year, candidate.ExternalIDs = title, year, meta.ids
	switch {
	case meta.conflict():
		candidate.Match = "ambiguous"
	case len(meta.ids) != 0:
		candidate.Match = "external_id"
	case title != "" && year != 0:
		candidate.Match = "title_only"
	default:
		candidate.Match = "unmatched"
	}
	candidate.ID = hex.EncodeToString(hash.Sum(nil))
	result.Candidates = append(result.Candidates, candidate)
	blocked[inode{uint64(stat.Dev), uint64(stat.Ino)}] = true
}

func stamp(stat unix.Stat_t) string {
	return fmt.Sprintf("%x:%x:%d:%d:%d:%d:%d", stat.Dev, stat.Ino, stat.Size,
		stat.Mtim.Sec, stat.Mtim.Nsec, stat.Ctim.Sec, stat.Ctim.Nsec)
}

func unchanged(root *os.Root, name string, file *os.File, before unix.Stat_t) bool {
	current, err := root.Lstat(name)
	if err != nil || !current.Mode().IsRegular() {
		return false
	}
	info, err := file.Stat()
	if err != nil || !os.SameFile(current, info) {
		return false
	}
	var after unix.Stat_t
	return unix.Fstat(int(file.Fd()), &after) == nil && after.Nlink == 1 && stamp(before) == stamp(after)
}

// Current reopens the reviewed entry and its sidecars immediately before the
// catalog write. A replacement, missing extra or newly excluded inode makes
// the old candidate ineligible.
func (lib *Library) Current(ctx context.Context, candidate Candidate) bool {
	index := slices.IndexFunc(lib.roots, func(dir directory) bool { return dir.id == candidate.RootID })
	if index < 0 {
		return false
	}
	config := lib.roots[index]
	blocked, err := lib.protectedInodes(ctx, true)
	if err != nil {
		return false
	}
	root, err := config.open()
	if err != nil {
		return false
	}
	defer func() { root.Close() }()
	if config.checkMarker(root) != nil {
		return false
	}
	path := filepath.FromSlash(candidate.Path)
	if !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." {
		return false
	}
	parent, name := filepath.Dir(path), filepath.Base(path)
	if parent != "." {
		for _, component := range strings.Split(parent, string(filepath.Separator)) {
			if info, err := root.Stat("."); err != nil || blocked[identity(info)] || ctx.Err() != nil {
				return false
			}
			child, err := openDirectory(root, component)
			if err != nil {
				return false
			}
			root.Close()
			root = child
		}
	}
	info, err := root.Stat(".")
	if err != nil || blocked[identity(info)] || ctx.Err() != nil {
		return false
	}
	blocked[identity(info)] = true
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return false
	}
	var snapshot Result
	if err := snapshot.scanMovies(ctx, config, root, parent, entries, name, blocked); err != nil {
		return false
	}
	return len(snapshot.Candidates) == 1 && snapshot.Candidates[0].ID == candidate.ID
}
