//go:build !windows

package libraryadoption

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/language"
)

type sidecar struct {
	root *os.Root
	path string // Relative to the movie folder.
	kind string // Empty for .plexmatch, which supplies metadata only.
}

func (side sidecar) stillInFolder(folder *os.Root) bool {
	if side.root == folder {
		return true
	}
	entry, err := folder.Lstat(filepath.Dir(side.path))
	opened, openErr := side.root.Stat(".")
	return err == nil && openErr == nil && os.SameFile(entry, opened)
}

func auxiliary(name string) bool {
	switch strings.ToLower(name) {
	case "sample", "samples", "trailer", "trailers", "extra", "extras":
		return true
	default:
		return false
	}
}

func subtitleDirectory(name string) bool {
	return strings.EqualFold(name, "subs") || strings.EqualFold(name, "subtitles")
}

// scanMovies uses the same association pass for scan and confirmation. During
// confirmation all movie names still determine ownership of the reviewed file.
func (result *Result) scanMovies(ctx context.Context, config directory, root *os.Root, relative string, entries []fs.DirEntry, reviewed string, blocked map[inode]bool) error {
	var movies []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && movieVideo(entry.Name()) {
			movies = append(movies, entry.Name())
		}
	}
	if len(movies) == 0 {
		return ctx.Err()
	}
	byMovie := make(map[string][]sidecar, len(movies))
	result.collectSidecars(config.id, relative, ".", root, entries, movies, byMovie)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if !entry.IsDir() || !subtitleDirectory(name) {
			continue
		}
		path := filepath.Join(relative, name)
		sub, err := openDirectory(root, name)
		if err != nil {
			result.issue(config.id, path, "unreadable_directory")
			continue
		}
		defer sub.Close()
		info, err := sub.Stat(".")
		if err != nil {
			result.issue(config.id, path, "unreadable_directory")
			continue
		}
		key := identity(info)
		if blocked[key] {
			result.issue(config.id, path, "excluded_alias")
			continue
		}
		blocked[key] = true
		children, err := fs.ReadDir(sub.FS(), ".")
		if err != nil {
			result.issue(config.id, path, "unreadable_directory")
			continue
		}
		result.collectSidecars(config.id, relative, name, sub, children, movies, byMovie)
	}
	for _, movie := range movies {
		if err := ctx.Err(); err != nil {
			return err
		}
		if reviewed == "" || reviewed == movie {
			result.inspect(config, root, relative, movie, byMovie[movie], len(movies) == 1, blocked)
		}
	}
	return nil
}

func (result *Result) collectSidecars(rootID, relative, subfolder string, root *os.Root, entries []fs.DirEntry, movies []string, byMovie map[string][]sidecar) {
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(subfolder, name)
		// scanDirectory reports these entries in the movie folder itself.
		switch {
		case !utf8.ValidString(name):
			if subfolder != "." {
				result.issue(rootID, filepath.Join(relative, subfolder), "invalid_path_encoding")
			}
			continue
		case entry.Type()&os.ModeSymlink != 0:
			if subfolder != "." {
				result.issue(rootID, filepath.Join(relative, path), "symlink")
			}
			continue
		case entry.IsDir():
			continue
		}
		kind := sidecarKind(name)
		if kind == "" && !(subfolder == "." && len(movies) == 1 && strings.EqualFold(name, ".plexmatch")) {
			continue
		}
		owner := sidecarOwner(name, kind, movies)
		if owner == "" {
			result.issue(rootID, filepath.Join(relative, path), "unassociated_sidecar")
			continue
		}
		byMovie[owner] = append(byMovie[owner], sidecar{root: root, path: path, kind: kind})
	}
}

func sidecarKind(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".nfo":
		return "nfo"
	case ".srt", ".ass", ".ssa", ".vtt", ".sub", ".idx", ".sup":
		return "subtitle"
	case ".jpg", ".jpeg", ".png", ".webp", ".tbn":
		return "image"
	default:
		return ""
	}
}

func sidecarOwner(name, kind string, movies []string) string {
	if len(movies) == 1 {
		return movies[0]
	}
	base := fileStem(name)
	var owner string
	var best int
	for _, movie := range movies {
		stem := fileStem(movie)
		if base == stem || strings.HasPrefix(base, stem+".") ||
			(kind == "image" && strings.HasPrefix(base, stem+"-")) {
			switch {
			case len(stem) > best:
				owner, best = movie, len(stem)
			case len(stem) == best:
				owner = ""
			}
		}
	}
	return owner
}

func fileStem(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
}

func subtitleTags(movieStem, name string) (lang string, forced, hi bool) {
	base := fileStem(name)
	stem := strings.ToLower(movieStem)
	if base == stem {
		return "und", false, false
	}
	suffix := strings.TrimPrefix(base, stem+".")
	lang = "und"
	// Work back from the extension so a title component before the tags
	// does not get interpreted as a flag or a second language.
	var foundLanguage bool
	for _, part := range slices.Backward(strings.Split(suffix, ".")) {
		switch part {
		case "forced":
			forced = true
		case "hi", "sdh":
			hi = true
		default:
			code, _, _ := strings.Cut(part, "-")
			if foundLanguage || len(code) < 2 || len(code) > 3 {
				return lang, forced, hi
			}
			tag, err := language.Parse(part)
			if err != nil {
				return lang, forced, hi
			}
			lang, foundLanguage = tag.String(), true
		}
	}
	return lang, forced, hi
}
