// Package fileclass is the product's single registry of file classes by
// extension (06-import.md IMP-005). The download file-content policy
// (05-downloads.md DLD-062) and import discovery classify files through it,
// so a file is "media", "archive" or "executable" in the same way
// everywhere.
package fileclass

import (
	"path"
	"strings"
)

// Class is a file class (05-downloads.md DownloadFile.class).
type Class string

const (
	Media      Class = "media"
	Extra      Class = "extra"
	Archive    Class = "archive"
	Sample     Class = "sample"
	Executable Class = "executable"
	Dangerous  Class = "dangerous"
	Other      Class = "other"
)

// Classes lists every class in a stable order.
var Classes = []Class{Media, Extra, Archive, Sample, Executable, Dangerous, Other}

// Kind is a media kind. Media extensions depend on it: a .cbz is media for
// comics and an archive for every other kind (DLD-066).
type Kind string

const (
	Movie Kind = "movie"
	TV    Kind = "tv"
	Music Kind = "music"
	Book  Kind = "book"
	Comic Kind = "comic"
)

var (
	video = set("mkv", "mp4", "m4v", "avi", "mov", "mpg", "mpeg", "ts", "m2ts", "mts", "webm", "wmv", "flv", "vob",
		"iso", "img", "divx", "xvid", "ogm", "ogv", "3gp", "mk3d", "wtv", "rmvb", "rm", "asf", "dvr-ms", "f4v")
	audio = set("flac", "mp3", "m4a", "m4b", "aac", "ogg", "opus", "wav", "wv", "ape", "alac", "aiff", "aif", "dsf",
		"dff", "wma", "mka", "cue")
	ebook  = set("epub", "mobi", "azw", "azw3", "kfx", "pdf", "djvu", "fb2", "lit", "txt", "rtf", "cbz", "cbr", "cb7")
	comic  = set("cbz", "cbr", "cb7", "cbt", "pdf", "epub")
	extras = set("srt", "ass", "ssa", "vtt", "sub", "idx", "sup", "nfo", "jpg", "jpeg", "png", "webp", "tbn", "gif",
		"log", "md5", "sfv", "sha1", "sha256", "par2", "lrc", "m3u", "m3u8", "txt", "url")
	archives = set("rar", "zip", "7z", "tar", "gz", "tgz", "bz2", "tbz2", "xz", "txz", "lz", "zst", "cab", "arj", "lzh",
		"cbz", "cbr", "cb7", "cbt")
	executables = set("exe", "msi", "msp", "bat", "cmd", "com", "scr", "ps1", "psm1", "vbs", "vb", "js", "jar", "apk",
		"app", "dll", "sys", "sh", "bash", "run", "bin", "elf", "dmg", "pkg", "deb", "rpm", "appimage", "msix", "py", "pl")
	dangerous = set("lnk", "pif", "hta", "wsf", "wsh", "wsc", "cpl", "reg", "vbe", "jse", "scf", "inf", "gadget",
		"application", "msc", "chm", "xll", "docm", "xlsm", "pptm", "iqy", "slk", "library-ms", "searchconnector-ms")
)

func set(values ...string) map[string]bool {
	out := make(map[string]bool, len(values))
	for _, value := range values {
		out[value] = true
	}
	return out
}

// Extension returns the lower-case extension of name without the dot.
func Extension(name string) string {
	return strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
}

// Of returns the class of a file for a media kind. name may be a path with
// '/' or '\' separators; only the base name is classified. An executable or
// dangerous extension wins over any other reading, so "movie.mkv.exe" is an
// executable.
func Of(name string, kind Kind) Class {
	base := baseName(name)
	ext := Extension(base)
	switch {
	case dangerous[ext]:
		return Dangerous
	case executables[ext] && !(kind == Book && ext == "txt"):
		return Executable
	}
	if mediaExtension(ext, kind) {
		if SampleName(name) {
			return Sample
		}
		return Media
	}
	switch {
	case archiveExtension(ext) || splitArchive(ext):
		return Archive
	case extras[ext]:
		return Extra
	default:
		return Other
	}
}

func baseName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	return path.Base(name)
}

func mediaExtension(ext string, kind Kind) bool {
	switch kind {
	case Music:
		return audio[ext]
	case Book:
		return ebook[ext]
	case Comic:
		return comic[ext]
	default:
		return video[ext]
	}
}

func archiveExtension(ext string) bool { return archives[ext] }

// splitArchive matches old-style RAR volumes (.r00–.r999) and numbered
// split archives (.001).
func splitArchive(ext string) bool {
	digits := ext
	if strings.HasPrefix(ext, "r") {
		digits = ext[1:]
	}
	if len(digits) < 2 || len(digits) > 3 {
		return false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// SampleName reports whether a media file is named as a sample: its last
// stem component is "sample" or "samples", or it sits in a "sample" folder.
func SampleName(name string) bool {
	name = strings.ReplaceAll(name, "\\", "/")
	if dir := path.Dir(name); dir != "." {
		for _, part := range strings.Split(dir, "/") {
			if p := strings.ToLower(part); p == "sample" || p == "samples" {
				return true
			}
		}
	}
	base := path.Base(name)
	stem := strings.TrimSuffix(base, path.Ext(base))
	stem = strings.TrimRight(stem, " ])")
	last := strings.LastIndexAny(stem, " ._-([")
	switch strings.ToLower(stem[last+1:]) {
	case "sample", "samples":
		return true
	default:
		return false
	}
}

// ComicArchive reports whether ext is a comic container (DLD-066): media for
// comics, never extracted or blocked as an archive.
func ComicArchive(ext string) bool {
	switch ext {
	case "cbz", "cbr", "cb7", "cbt":
		return true
	default:
		return false
	}
}

// Classify supplies the string-valued classification used by staged jobs.
func Classify(name, kind string) string { return string(Of(name, Kind(kind))) }
