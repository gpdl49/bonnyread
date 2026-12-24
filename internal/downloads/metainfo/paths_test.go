package metainfo

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	bt "github.com/autobrr/go-torrent/metainfo"
)

func str(s string) string { return fmt.Sprintf("%d:%s", len(s), s) }

func list(parts ...string) string {
	var b strings.Builder
	b.WriteString("l")
	for _, p := range parts {
		b.WriteString(str(p))
	}
	return b.String() + "e"
}

const tail = "12:piece lengthi16384e6:pieces20:01234567890123456789e"

// single builds a one-file info dictionary; alt, when non-empty, is the raw
// bencoded "name.utf-8" value.
func single(name, alt string) string {
	info := "d6:lengthi1e4:name" + str(name)
	if alt != "" {
		info += "10:name.utf-8" + alt
	}
	return info + tail
}

type file struct{ path, alt string } // raw bencoded values

func multi(files ...file) string {
	info := "d5:filesl"
	for _, f := range files {
		info += "d6:lengthi1e4:path" + f.path
		if f.alt != "" {
			info += "10:path.utf-8" + f.alt
		}
		info += "e"
	}
	return info + "e4:name1:x" + tail
}

func read(info string) (Verified, string, error) {
	payload := torrent(info)
	got, err := Read(strings.NewReader(payload), bt.HashBytes([]byte(info)).HexString())
	return got, payload, err
}

var unsafeSegments = map[string]string{
	"dot": ".", "dotdot": "..", "slash": "a/b", "leading slash": "/a", "backslash": `a\b`,
	"unc": `\\h`, "drive": "C:x", "bare drive": "z:", "nul": "a\x00b", "control": "a\x1fb",
	"del": "a\x7fb", "overlong slash": "\xc0\xaf", "overlong dot": "\xc0\xae", "invalid": "a\xff",
	"surrogate": "\xed\xa0\x80", "truncated rune": "caf\xc3",
}

func TestUnsafeNames(t *testing.T) {
	for name, s := range unsafeSegments {
		t.Run(name, func(t *testing.T) {
			for _, info := range []string{
				single(s, ""), single("x", str(s)),
				multi(file{list(s), ""}), multi(file{list("x"), list(s)}),
				multi(file{list("d", s), ""}), multi(file{list("d", "x"), list("d", s)}),
			} {
				if got, _, err := read(info); err != ErrInvalid || got.Bytes != nil {
					t.Fatalf("accepted %q in %q: %v", s, info, err)
				}
			}
			info := strings.Replace(multi(file{list("x"), ""}), "4:name1:x", "4:name"+str(s), 1)
			if _, _, err := read(info); err != ErrInvalid {
				t.Fatalf("accepted multi-file root %q: %v", s, err)
			}
		})
	}
}

func TestMalformedAlternates(t *testing.T) {
	for _, info := range []string{
		single("x", "i1e"), single("x", "0:"), single("x", list("x")),
		multi(file{list("x"), "le"}), multi(file{list("x"), "1:x"}), multi(file{list("x"), "li1ee"}),
	} {
		if _, _, err := read(info); err != ErrInvalid {
			t.Fatalf("accepted %q: %v", info, err)
		}
	}
}

func TestPathCollisions(t *testing.T) {
	for name, files := range map[string][]file{
		"duplicate":              {{list("a"), ""}, {list("a"), ""}},
		"nested duplicate":       {{list("d", "a"), ""}, {list("d", "a"), ""}},
		"case duplicate":         {{list("A"), ""}, {list("a"), ""}},
		"unicode case duplicate": {{list("Ä"), ""}, {list("ä"), ""}},
		"kelvin sign":            {{list("K"), ""}, {list("k"), ""}},
		"file then directory":    {{list("a"), ""}, {list("a", "b"), ""}},
		"directory then file":    {{list("a", "b"), ""}, {list("A"), ""}},
		"deep conflict":          {{list("a", "b", "c"), ""}, {list("a", "b"), ""}},
		"alternate duplicate":    {{list("a"), list("c")}, {list("b"), list("c")}},
		"alternate conflict":     {{list("a"), list("c")}, {list("b"), list("c", "d")}},
		"alternate vs fallback":  {{list("a"), list("b")}, {list("b"), ""}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := read(multi(files...)); err != ErrInvalid {
				t.Fatalf("accepted %s: %v", name, err)
			}
		})
	}
}

// Valid Unicode is accepted exactly as encoded: no normalization, case change
// or rewriting of the original payload.
func TestSafePathsPreserved(t *testing.T) {
	for _, info := range []string{
		single("café", ""), single("café", ""), single("x", str("日本語")),
		single("..a", ""), single("a..", ""), single(".hidden", ""), single("Movie: Cut", ""),
		single("ab:c", ""), single("�", ""), single("\U0001f600", ""),
		multi(file{list("d", "a"), ""}, file{list("d", "b"), ""}, file{list("ab"), ""}),
		multi(file{list("café"), ""}, file{list("café"), ""}),
		multi(file{list("a"), list("ä")}, file{list("b"), list("ö", "x")}),
	} {
		got, payload, err := read(info)
		if err != nil || !bytes.Equal(got.Bytes, []byte(payload)) {
			t.Fatalf("rejected or rewrote %q: %v", info, err)
		}
	}
}
