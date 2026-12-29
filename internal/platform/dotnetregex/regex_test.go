package dotnetregex

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNormalizeUnicodeBlocks(t *testing.T) {
	tests := []struct {
		pattern, match, miss string
	}{
		{`^\p{IsGreekandCoptic}+$`, "αΩ", "A"},
		{`^[\p{IsBasicLatin}\p{IsCJKUnifiedIdeographs}]+$`, "A雪", "Ω"},
		{`^[\P{IsBasicLatin}A]$`, "雪", "Z"},
		{`^\P{IsBasicLatin}$`, "🕯", "A"},
		{`^\p{IsSpecials}$`, "￾", "￯"},
		{`^[\p{IsBasicLatin}-[\p{L}]]$`, "0", "A"},
		{`^\[\\p\{IsBasicLatin\}\]$`, `[\p{IsBasicLatin}]`, "A"},
		{`\p{IsCyrillic}+`, "Привет", "Hello"},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			re, err := NewCache(4).Compile(tt.pattern)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok, err := re.Match(NewText(tt.match)); !ok || err != nil {
				t.Fatalf("no match on %q: %v", tt.match, err)
			}
			if _, ok, err := re.Match(NewText(tt.miss)); ok || err != nil {
				t.Fatalf("matched %q: %v", tt.miss, err)
			}
		})
	}
	for _, pattern := range []string{`\p{IsImaginaryBlock}`, `\p{IsGreek`} {
		if _, err := Normalize(pattern); !errors.Is(err, ErrUnknownBlock) {
			t.Fatalf("%s: err = %v", pattern, err)
		}
	}
	// General categories and other escapes pass through unchanged.
	for _, pattern := range []string{`\p{L}\P{Nd}`, `\\p{IsGreek}`, `(?<=^|[\s.-])FLUX\b`} {
		if got, err := Normalize(pattern); err != nil || got != pattern {
			t.Fatalf("%s rewritten to %q (%v)", pattern, got, err)
		}
	}
}

func TestDotNetSemantics(t *testing.T) {
	tests := []struct {
		pattern, input string
		want           bool
	}{
		// The lookbehind idiom RE2 cannot compile (D1).
		{`(?<=^|[\s.-])FLUX\b`, "Movie.2020.1080p.WEB-DL.DDP5.1.H.264-FLUX", true},
		{`(?<=^|[\s.-])FLUX\b`, "Movie.2020.1080p.WEB-DL-FLUXX", false},
		// IgnoreCase is always on.
		{`\bREMUX\b`, "movie.2020.remux", true},
		// Unicode-aware \d, \w and \b (EVL-040).
		{`^\d+$`, "١٢٣", true},
		{`^\w+$`, "Amélie", true},
		{`\bété\b`, "Un été", true},
		// Back-references and named groups.
		{`(?<sep>[._ ])S01\k<sep>`, "Show.S01.1080p", true},
		{`(?<sep>[._ ])S01\k<sep>`, "Show.S01 1080p", false},
	}
	for _, tt := range tests {
		re, err := Compile(tt.pattern)
		if err != nil {
			t.Fatalf("%s: %v", tt.pattern, err)
		}
		if _, got, err := re.Match(NewText(tt.input)); got != tt.want || err != nil {
			t.Errorf("%s on %q = %v (%v), want %v", tt.pattern, tt.input, got, err, tt.want)
		}
	}
}

func TestCompileErrorOmitsPattern(t *testing.T) {
	_, err := Compile(`secret(unclosed`)
	var compileErr *CompileError
	if !errors.As(err, &compileErr) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "secret") {
		t.Fatalf("error message contains the pattern: %v", err)
	}
}

func TestMatchTimeout(t *testing.T) {
	if timeoutScale == 1 && MatchTimeout != 100*time.Millisecond {
		t.Fatalf("production timeout = %v, want 100ms (PRF-099)", MatchTimeout)
	}
	re, err := NewCache(1).Compile(`^(a+)+$`)
	if err != nil {
		t.Fatal(err)
	}
	input := NewText(strings.Repeat("a", 5000) + "!")
	_, ok, err := re.Match(input)
	if ok || !errors.Is(err, ErrTimeout) {
		t.Fatalf("pathological pattern: ok=%v err=%v", ok, err)
	}
	if !re.Slow() || re.Timeouts() != 1 {
		t.Fatalf("timeouts = %d, slow = %v", re.Timeouts(), re.Slow())
	}
}

func TestCacheIsContentAddressedAndBounded(t *testing.T) {
	cache := NewCache(2)
	first, err := cache.Compile(`\p{IsGreek}x`)
	if err != nil {
		t.Fatal(err)
	}
	// The same normalised text is one entry, whatever its spelling.
	again, _ := cache.Compile(`\p{IsGreekandCoptic}x`)
	if first != again || cache.Len() != 1 {
		t.Fatalf("normalised duplicate compiled twice (len %d)", cache.Len())
	}
	_, _ = cache.Compile("b")
	_, _ = cache.Compile("c")
	if cache.Len() != 2 {
		t.Fatalf("len = %d, want 2", cache.Len())
	}
	if evicted, _ := cache.Compile(`\p{IsGreek}x`); evicted == first {
		t.Fatal("least recently used entry was not evicted")
	}
	if _, err := cache.Compile("("); err == nil || cache.Len() != 2 {
		t.Fatalf("compile error cached or accepted: %v, len %d", err, cache.Len())
	}
}

func TestMandatoryLiteral(t *testing.T) {
	tests := []struct{ pattern, want string }{
		{`(?<=^|[\s.-])FLUX\b`, "flux"},
		{`\bDTS[-_. ]?X\b`, "dts"},
		{`\b(DTS[-_. ]?X)\b`, "dts"},
		{`foo(bar)?baz+q{2,3}`, "foo"},
		{`abc+def`, "abc"},
		{`ab*cdef`, "cdef"},
		{`x(?:abcd)y`, "abcd"},
		{`(?:abcd)?xy`, "xy"},
		{`(?:abcd){0,2}xy`, "xy"},
		{`(?:abcd){1,2}`, "abcd"},
		{`ab|cd`, ""},
		{`x(?:abc|abd)y`, ""},
		{`(?=abcd)xy`, "xy"},
		{`(?<!abcd)xy`, "xy"},
		{`(?i)Atmos`, "atmos"},
		{`(?-i:ATMOS)`, "atmos"},
		{`(?x) a b c`, ""},
		{`(?x:abc)`, ""},
		{`\.\-\ x`, ".- x"},
		{`a{,2}bc`, "a{,2}bc"},
		{`a{2}bc`, "bc"},
		{`a{2}b`, ""},
		{`ab\d+cd`, "ab"},
		{`[abc]defg`, "defg"},
		{`[a-z-[aeiou]]xyz`, "xyz"},
		{`[]x]yz`, "yz"},
		// .NET scans [:name:] inside a class and may absorb a ']'.
		{`[A[::]0]`, ""},
		{`[A[:x:]0]yz`, ""},
		{`[[:alpha:]]bc`, ""},
		{`[a-z-[:]]yz`, ""},
		{`[A[x]0]`, "0]"},
		{`(?#note)abc`, "abc"},
		{`(?<grp>abc)de`, "abc"},
		{`(?'grp'abc)de`, "abc"},
		{`(?<a-b>abc)de`, "de"},
		{`(?(x)abc|def)gh`, "gh"},
		{`\x41\x42CD`, "cd"},
		{`\u0041\u0042CD`, "cd"},
		{`ÉTÉ`, "été"},
		{`(abc`, ""},
		{`abc)`, ""},
		{`\`, ""},
		{`a`, ""},
	}
	for _, tt := range tests {
		if got := mandatoryLiteral(tt.pattern); got != tt.want {
			t.Errorf("mandatoryLiteral(%q) = %q, want %q", tt.pattern, got, tt.want)
		}
	}
}

// CI fuzzing found [A[::]0]: .NET reads [::] inside the class, so the
// class ends at the last ']' and "0" matches. The prefilter used to require
// "0]" and rejected it.
func TestPrefilterPosixBracketInClass(t *testing.T) {
	for _, tt := range []struct {
		pattern, input string
		want           bool
	}{
		{`[A[::]0]`, "0", true},
		{`[A[:x:]0]`, "0", true},
		{`[A[x]0]`, "x0]", true},
		{`[A[x]0]`, "0", false},
	} {
		re, err := NewCache(1).Compile(tt.pattern)
		if err != nil {
			t.Fatal(err)
		}
		_, filtered, err := re.Match(NewText(tt.input))
		if err != nil {
			t.Fatal(err)
		}
		_, unfiltered, err := re.MatchUnfiltered(NewText(tt.input))
		if err != nil {
			t.Fatal(err)
		}
		if filtered != tt.want || unfiltered != tt.want {
			t.Errorf("%q on %q: filtered %v, unfiltered %v, want %v", tt.pattern, tt.input, filtered, unfiltered, tt.want)
		}
	}
}

// The prefilter must never change a result (EVL-047).
func FuzzPrefilter(f *testing.F) {
	seeds := []struct{ pattern, input string }{
		{`(?<=^|[\s.-])FLUX\b`, "Movie.2020.1080p.WEB-DL.H.264-FLUX"},
		{`\bDTS[-_. ]?X\b`, "Movie.DTS-X.7.1"},
		{`foo(bar)?baz+`, "FOOBAZZZ"},
		{`(?-i:ABC)d`, "abcD"},
		{`a{,2}bc`, "a{,2}BC"},
		{`ÉTÉ`, "été"},
		{`K`, "K"},
		{`(?<x>ab)\k<x>`, "ABab"},
		{`[\p{IsBasicLatin}-[a-z]]q`, "Zq"},
		// .NET backreferences without k: \'name' and \<name>.
		{`\'0'*`, "0"},
		{`(?<n>ab)\<n>c`, "ababc"},
		{`\'a`, "'a"},
		{`\<a`, "<a"},
		{`[A[::]0]`, "0"},
		{`[A[:x:]0]`, "0"},
	}
	for _, seed := range seeds {
		f.Add(seed.pattern, seed.input)
	}
	f.Fuzz(func(t *testing.T, pattern, input string) {
		if len(pattern) > 256 || len(input) > 512 {
			return
		}
		re, err := NewCache(1).Compile(pattern)
		if err != nil {
			return
		}
		text := NewText(input)
		_, filtered, err1 := re.Match(text)
		_, unfiltered, err2 := re.MatchUnfiltered(text)
		if err1 != nil || err2 != nil {
			return
		}
		if filtered != unfiltered {
			t.Fatalf("prefilter %q changed the result for %q on %q: %v != %v",
				re.Literal(), pattern, input, filtered, unfiltered)
		}
	})
}

func TestMatchGroups(t *testing.T) {
	re, err := Compile(`(?<res>\d{3,4}p)[ .](?<src>bluray|web-?dl)?(x26[45])?`)
	if err != nil {
		t.Fatal(err)
	}
	groups, ok, err := re.MatchGroups(NewText("Film.2024.1080p.WEB-DL.H264"))
	if err != nil || !ok {
		t.Fatalf("match = %v, %v", ok, err)
	}
	byName := map[string]Group{}
	for _, g := range groups {
		byName[g.Name] = g
	}
	if byName["0"].Value != "1080p.WEB-DL" || byName["res"].Value != "1080p" || byName["src"].Value != "WEB-DL" ||
		byName["1"].Matched || byName["res"].Index != 10 {
		t.Fatalf("groups = %+v", groups)
	}
	if _, ok, err := re.MatchGroups(NewText("no resolution here")); ok || err != nil {
		t.Fatalf("non-match = %v, %v", ok, err)
	}
}
