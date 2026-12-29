package metainfo

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// validatePaths rejects names and file paths that a client could resolve
// outside its download directory, or onto another entry. Clients may prefer
// the BEP 3 "name.utf-8" and "path.utf-8" alternates over "name" and "path",
// so both views must be safe and free of collisions. Names are validated, not
// normalized: accepted bytes are returned unchanged by Read.
//
// The checks are conservative and purely syntactic. They do not normalize
// Unicode (NFC and NFD spellings of one name are distinct here), reserve
// Windows device names, strip trailing dots or spaces, or bound path length.
// Case-insensitive collisions use Unicode simple folding only.
func validatePaths(info map[string]any) bool {
	name, _ := info["name"].(string)
	altName, ok := alternate(info["name.utf-8"], name)
	if !ok || !safeSegment(name) || !safeSegment(altName) {
		return false
	}
	if _, single := info["length"]; single {
		return true
	}
	files, _ := info["files"].([]any)
	plain := make([][]string, 0, len(files))
	alt := make([][]string, 0, len(files))
	for _, row := range files {
		file, _ := row.(map[string]any)
		p, ok := segments(file["path"])
		if !ok {
			return false
		}
		a := p
		if v, present := file["path.utf-8"]; present {
			if a, ok = segments(v); !ok {
				return false
			}
		}
		plain, alt = append(plain, p), append(alt, a)
	}
	return distinct(plain) && distinct(alt)
}

// alternate returns fallback when the optional value is absent.
func alternate(v any, fallback string) (string, bool) {
	if v == nil {
		return fallback, true
	}
	s, ok := v.(string)
	return s, ok
}

func segments(v any) ([]string, bool) {
	list, _ := v.([]any)
	if len(list) == 0 {
		return nil, false
	}
	out := make([]string, len(list))
	for i, part := range list {
		s, ok := part.(string)
		if !ok || !safeSegment(s) {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

// safeSegment accepts one nonempty, valid UTF-8 path component. Go's decoder
// rejects overlong forms (such as C0 AF for "/") and surrogate encodings, so
// no alternate byte spelling of a separator or dot can pass.
func safeSegment(s string) bool {
	if s == "" || s == "." || s == ".." || !utf8.ValidString(s) {
		return false
	}
	if len(s) >= 2 && s[1] == ':' && ('a' <= s[0]|0x20 && s[0]|0x20 <= 'z') {
		return false // drive prefix such as "C:"
	}
	for _, r := range s {
		if r == '/' || r == '\\' || r < 0x20 || r == 0x7f {
			return false // separators, NUL and other control characters
		}
	}
	return true
}

// distinct rejects duplicate files and a file that is also a directory, after
// case folding.
func distinct(paths [][]string) bool {
	files := make(map[string]bool, len(paths))
	dirs := make(map[string]bool)
	for _, path := range paths {
		var key strings.Builder
		for i, segment := range path {
			if i > 0 {
				key.WriteByte('/')
			}
			key.WriteString(fold(segment))
			if i < len(path)-1 {
				if files[key.String()] {
					return false
				}
				dirs[key.String()] = true
			}
		}
		k := key.String()
		if files[k] || dirs[k] {
			return false
		}
		files[k] = true
	}
	return true
}

func fold(s string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			least = min(least, f)
		}
		return least
	}, s)
}
