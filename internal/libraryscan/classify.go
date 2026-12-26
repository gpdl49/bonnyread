// Package libraryscan lists movie and TV root folders and reconciles what is on disk
// with the catalog (06-import.md §18): new, changed, moved and missing files,
// extras (§15) and unmapped files. It never writes to, moves or deletes a
// file in a root. The watcher (watch.go) only schedules scans; scans are the
// source of truth.
package libraryscan

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/language"
)

// Class is the FileClass of a discovered file (06-import.md Concepts),
// limited to the classes a movie scan distinguishes.
type Class string

const (
	ClassVideo    Class = "video"
	ClassSubtitle Class = "subtitle"
	ClassNFO      Class = "nfo"
	ClassImage    Class = "image"
	ClassOther    Class = "other"
)

// Extra kinds match the catalog's ExtraFile kinds.
const (
	ExtraSubtitle = "subtitle"
	ExtraNFO      = "nfo"
	ExtraImage    = "image"
)

// Classify returns the class of a file name by extension. Hidden files and
// names that are not valid UTF-8 are ClassOther.
func Classify(name string) Class {
	if strings.HasPrefix(name, ".") || !utf8.ValidString(name) {
		return ClassOther
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".mkv", ".mp4", ".m4v", ".avi", ".mov", ".mpg", ".mpeg", ".ts", ".webm":
		if auxiliaryVideo(name) {
			return ClassOther
		}
		return ClassVideo
	case ".srt", ".ass", ".ssa", ".vtt", ".sub", ".idx", ".sup":
		return ClassSubtitle
	case ".nfo":
		return ClassNFO
	case ".jpg", ".jpeg", ".png", ".webp", ".tbn":
		return ClassImage
	default:
		return ClassOther
	}
}

// auxiliaryVideo reports samples, trailers and extras named by their last
// stem component, as library adoption does.
func auxiliaryVideo(name string) bool {
	stem := strings.TrimSuffix(name, path.Ext(name))
	stem = strings.TrimRight(stem, " ])")
	last := strings.LastIndexAny(stem, " ._-([")
	switch strings.ToLower(stem[last+1:]) {
	case "sample", "samples", "trailer", "trailers", "extra", "extras":
		return true
	default:
		return false
	}
}

func extraKind(class Class) string {
	switch class {
	case ClassSubtitle:
		return ExtraSubtitle
	case ClassNFO:
		return ExtraNFO
	case ClassImage:
		return ExtraImage
	default:
		return ""
	}
}

// subtitleDirectory names the per-movie subtitle folders searched for
// sidecars (IMP-072).
func subtitleDirectory(name string) bool {
	return strings.EqualFold(name, "subs") || strings.EqualFold(name, "subtitles")
}

// SidecarScanScope includes a subtitle subfolder's parent video when a
// watcher observes a change inside the subfolder.
func SidecarScanScope(folder string) string {
	if subtitleDirectory(path.Base(folder)) {
		return path.Dir(folder)
	}
	return folder
}

func fileStem(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, path.Ext(name)))
}

// extraOwner returns the video in videos (base names in one folder) that
// owns the sidecar name: the only video, or the longest video stem that is
// the sidecar's stem or a dot-separated prefix of it (images also accept
// "<stem>-poster"). A tie leaves the sidecar unassociated.
func extraOwner(name, kind string, videos []string) string {
	if len(videos) == 1 {
		return videos[0]
	}
	base := fileStem(name)
	var owner string
	var best int
	for _, video := range videos {
		stem := fileStem(video)
		if base == stem || strings.HasPrefix(base, stem+".") || (kind == ExtraImage && strings.HasPrefix(base, stem+"-")) {
			switch {
			case len(stem) > best:
				owner, best = video, len(stem)
			case len(stem) == best:
				owner = ""
			}
		}
	}
	return owner
}

// subtitleTags parses `<stem>.<lang>[.hi|.sdh][.forced].<ext>` (IMP-072).
// An unparseable suffix leaves the language "und".
func subtitleTags(videoStem, name string) (lang string, forced, hi bool) {
	base := fileStem(name)
	stem := strings.ToLower(videoStem)
	lang = "und"
	if base == stem || !strings.HasPrefix(base, stem+".") {
		return lang, false, false
	}
	var found bool
	for _, part := range slices.Backward(strings.Split(strings.TrimPrefix(base, stem+"."), ".")) {
		switch part {
		case "forced":
			forced = true
		case "hi", "cc", "sdh":
			hi = true
		default:
			code, _, _ := strings.Cut(part, "-")
			if found || len(code) < 2 || len(code) > 3 {
				return lang, forced, hi
			}
			tag, err := language.Parse(part)
			if err != nil {
				return lang, forced, hi
			}
			lang, found = tag.String(), true
		}
	}
	return lang, forced, hi
}

var yearPattern = regexp.MustCompile(`(?:^|[\s._\-(\[])((?:19|20)\d{2})(?:$|[\s._\-)\]])`)

// ParseTitle extracts a title and year from a movie file or folder name,
// for example "Blade Runner (1982) [Final Cut].mkv" → "Blade Runner", 1982.
// The last year-like token with a title before it is the year, so titles
// that start with or contain a year keep it. It returns year 0 when the name
// carries no year. A known media or sidecar extension is removed first;
// folder names keep every dot.
func ParseTitle(name string) (string, int) {
	if Classify(name) != ClassOther {
		name = strings.TrimSuffix(name, path.Ext(name))
	}
	matches := yearPattern.FindAllStringSubmatchIndex(name, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		start, end := matches[i][2], matches[i][3]
		title := cleanTitle(strings.TrimRight(name[:start], " ._-(["))
		if title == "" {
			continue
		}
		year, _ := strconv.Atoi(name[start:end])
		return title, year
	}
	return cleanTitle(name), 0
}

func cleanTitle(value string) string {
	value = strings.Map(func(r rune) rune {
		if r == '.' || r == '_' {
			return ' '
		}
		return r
	}, value)
	return strings.Join(strings.Fields(value), " ")
}

// SameTitle compares titles ignoring case, punctuation and spacing.
func SameTitle(a, b string) bool {
	normal := func(value string) string {
		var out strings.Builder
		for _, r := range strings.ToLower(value) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				out.WriteRune(r)
			}
		}
		return out.String()
	}
	return normal(a) != "" && normal(a) == normal(b)
}
