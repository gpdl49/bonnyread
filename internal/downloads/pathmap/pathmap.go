// Package pathmap translates paths between a download client and this
// Bonnyread deployment (05-downloads DLD-024).
//
// A mapping replaces a remote prefix, as the client reports and accepts
// paths, with a local prefix, as every Bonnyread node sees the same
// directory. Mappings are per client and never per node. Observations are
// mapped once when they are ingested (ToLocal), and save paths inversely
// when they are sent (ToRemote). The longest matching prefix wins, matched on
// whole path components. A path that no mapping covers is left unchanged.
package pathmap

import (
	"errors"
	"path"
	"path/filepath"
	"strings"
)

// MaxMappings bounds the mappings of one client.
const MaxMappings = 32

// MaxPrefix bounds the length of one prefix in bytes.
const MaxPrefix = 2048

// Mapping maps the client path Remote to the local path Local. Remote is an
// absolute POSIX path; Local is an absolute path on this platform.
type Mapping struct {
	Remote string
	Local  string
}

// Map is a validated, immutable set of mappings for one client. The zero
// value maps nothing.
type Map struct{ mappings []Mapping }

var (
	// ErrInvalid reports a prefix that is not a clean absolute path.
	ErrInvalid = errors.New("pathmap: prefixes must be clean absolute paths")
	// ErrDuplicate reports two mappings with the same remote or local prefix,
	// which would make one direction ambiguous.
	ErrDuplicate = errors.New("pathmap: remote and local prefixes must be unique")
	// ErrTooMany reports more than MaxMappings mappings.
	ErrTooMany = errors.New("pathmap: too many mappings")
)

// New validates mappings. Prefixes are cleaned of a trailing separator; any
// other unclean form, a relative path or a control character is rejected.
func New(mappings []Mapping) (Map, error) {
	if len(mappings) > MaxMappings {
		return Map{}, ErrTooMany
	}
	out := make([]Mapping, 0, len(mappings))
	remotes, locals := map[string]bool{}, map[string]bool{}
	for _, m := range mappings {
		remote, ok := cleanRemote(m.Remote)
		if !ok {
			return Map{}, ErrInvalid
		}
		local, ok := cleanLocal(m.Local)
		if !ok {
			return Map{}, ErrInvalid
		}
		if remotes[remote] || locals[local] {
			return Map{}, ErrDuplicate
		}
		remotes[remote], locals[local] = true, true
		out = append(out, Mapping{Remote: remote, Local: local})
	}
	return Map{mappings: out}, nil
}

// Mappings returns a copy of the cleaned mappings in their saved order.
func (m Map) Mappings() []Mapping { return append([]Mapping(nil), m.mappings...) }

// Empty reports whether the map has no mappings.
func (m Map) Empty() bool { return len(m.mappings) == 0 }

// Key is a comparable identity of the map, for caches.
func (m Map) Key() string {
	var b strings.Builder
	for _, item := range m.mappings {
		b.WriteString(item.Remote)
		b.WriteByte(0)
		b.WriteString(item.Local)
		b.WriteByte(0)
	}
	return b.String()
}

// ToLocal maps a path the client reported to the local path.
func (m Map) ToLocal(remote string) string {
	if remote == "" || !path.IsAbs(remote) {
		return remote
	}
	clean := path.Clean(remote)
	best := -1
	for i, item := range m.mappings {
		if within(item.Remote, clean, "/") && (best < 0 || len(item.Remote) > len(m.mappings[best].Remote)) {
			best = i
		}
	}
	if best < 0 {
		return remote
	}
	item := m.mappings[best]
	rest := strings.TrimPrefix(strings.TrimPrefix(clean, item.Remote), "/")
	if rest == "" {
		return item.Local
	}
	return filepath.Join(item.Local, filepath.FromSlash(rest))
}

// ToRemote maps a local path to the path the client must receive.
func (m Map) ToRemote(local string) string {
	if local == "" || !filepath.IsAbs(local) {
		return local
	}
	clean := filepath.Clean(local)
	best := -1
	for i, item := range m.mappings {
		if within(item.Local, clean, string(filepath.Separator)) && (best < 0 || len(item.Local) > len(m.mappings[best].Local)) {
			best = i
		}
	}
	if best < 0 {
		return local
	}
	item := m.mappings[best]
	rest := strings.TrimPrefix(strings.TrimPrefix(clean, item.Local), string(filepath.Separator))
	if rest == "" {
		return item.Remote
	}
	return path.Join(item.Remote, filepath.ToSlash(rest))
}

// within reports whether p is prefix or below it, on component boundaries.
func within(prefix, p, sep string) bool {
	if p == prefix {
		return true
	}
	if strings.HasSuffix(prefix, sep) {
		// Only a root ends with a separator.
		return strings.HasPrefix(p, prefix)
	}
	return strings.HasPrefix(p, prefix+sep)
}

func cleanRemote(p string) (string, bool) {
	if p == "" || len(p) > MaxPrefix || strings.ContainsAny(p, "\x00\r\n") || !path.IsAbs(p) {
		return "", false
	}
	if p != "/" {
		p = strings.TrimSuffix(p, "/")
	}
	return p, path.Clean(p) == p
}

func cleanLocal(p string) (string, bool) {
	if p == "" || len(p) > MaxPrefix || strings.ContainsAny(p, "\x00\r\n") || !filepath.IsAbs(p) {
		return "", false
	}
	if trimmed := strings.TrimRight(p, `/\`); trimmed != "" && filepath.IsAbs(trimmed) {
		p = trimmed
	}
	return p, filepath.Clean(p) == p
}
