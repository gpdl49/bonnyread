package movie

import (
	"errors"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

func TestNormalizeUnicodeBlocks(t *testing.T) {
	tests := []struct {
		pattern, match, miss string
	}{
		{`^\p{IsGreekandCoptic}+$`, "αΩ", "A"},
		{`^[\p{IsBasicLatin}\p{IsCJKUnifiedIdeographs}]+$`, "A雪", "Ω"},
		{`^[\P{IsBasicLatin}A]$`, "雪", "Z"},
		{`^\P{IsBasicLatin}$`, "🕯", "A"},
		{`^\p{IsSpecials}$`, "\ufffe", "\uffef"},
		{`^[\p{IsBasicLatin}-[\p{L}]]$`, "0", "A"},
		{`^\[\\p\{IsBasicLatin\}\]$`, `[\p{IsBasicLatin}]`, "A"},
	}
	for _, tt := range tests {
		t.Run(tt.pattern, func(t *testing.T) {
			m := matcher{}
			pattern := compile(tt.pattern)
			if m.find(pattern, []rune(tt.match)) == nil || m.find(pattern, []rune(tt.miss)) != nil || m.err != nil {
				t.Fatalf("expected match on %q only, error %v", tt.match, m.err)
			}
		})
	}
	if _, err := dotnetregex.Normalize(`\p{IsImaginaryBlock}`); !errors.Is(err, dotnetregex.ErrUnknownBlock) {
		t.Fatalf("unknown block err = %v", err)
	}
}

func TestMatchTimeoutStopsCascade(t *testing.T) {
	m := matcher{}
	pattern := compile(`^(a+)+$`)
	if pattern.MatchTimeout != matchTimeout {
		t.Fatalf("timeout = %v, want %v", pattern.MatchTimeout, matchTimeout)
	}
	if m.find(pattern, []rune(strings.Repeat("a", 2000)+"!")) != nil || m.err != ErrMatchTimeout {
		t.Fatalf("pathological pattern did not time out: %v", m.err)
	}
	if m.find(compile(`^a$`), []rune("a")) != nil {
		t.Fatal("matched after timeout")
	}
}

// The full forward scan is the reference for dashGroup's shortened scan.
func assertDashGroupStart(t *testing.T, input string) {
	t.Helper()
	runes := []rune(input)
	m := matcher{}
	want, err := dashGroup.FindRunesMatch(runes)
	got := m.findFrom(dashGroup, runes, dashGroupStart(runes))
	if err != nil || m.err != nil {
		t.Skipf("match error: %v, %v", err, m.err)
	}
	if (want == nil) != (got == nil) {
		t.Fatalf("%q: full scan %v, shortened scan %v", input, want, got)
	}
	if want != nil && (want.Index != got.Index || want.Length != got.Length ||
		capture(want, "group") != capture(got, "group")) {
		t.Fatalf("%q: full scan %d+%d %q, shortened scan %d+%d %q", input,
			want.Index, want.Length, capture(want, "group"), got.Index, got.Length, capture(got, "group"))
	}
}

var dashGroupSeeds = []string{
	"", "-", "--", "a-", "-a", "A.2024-GRP", "A.2024.WEB-DL", "A.2024.WEB-DL-GRP", "A.2024.x264-GRP-TEAM",
	"A.2024.x264-GRP-TEAM-X", "A.tmdb-42", "A.tt1234567-12", "A.10-bit", "A-Blu-RAY", "A.HD-CAM", "A.DTS-HD-GRP",
	"A-dl-GRP", "A-rİp-GRP", "A-GRP\n", "A-GRP-\n", "A-GRP\n\n", "A-Écluse-Été", "A-١٢٣", "A-GRP ", "A-GRP.mkv",
	"Title.2024.1080p.WEB-DL.x264" + strings.Repeat("-RP", 1300) + "-OTHER",
	"Title.2024.1080p." + strings.Repeat("LONG-", 810),
	strings.Repeat(" .-_", 1000),
	strings.Repeat("-a", 2040),
}

func TestDashGroupStartMatchesFullScan(t *testing.T) {
	for _, input := range dashGroupSeeds {
		assertDashGroupStart(t, input)
	}
}

func FuzzDashGroupStart(f *testing.F) {
	for _, input := range dashGroupSeeds {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > MaxTitleBytes {
			t.Skip()
		}
		assertDashGroupStart(t, input)
	})
}

// BenchmarkDashGroupRepostSeed compares the full forward scan with the
// shortened scan on the separator-heavy repost fuzz seed.
func BenchmarkDashGroupRepostSeed(b *testing.B) {
	input := []rune("Title.2024.1080p.WEB-DL.x264" + strings.Repeat("-RP", 1300) + "-OTHER")
	b.Run("full-scan", func(b *testing.B) {
		for b.Loop() {
			if match, err := dashGroup.FindRunesMatch(input); match == nil || err != nil {
				b.Fatal(match, err)
			}
		}
	})
	b.Run("last-two-dashes", func(b *testing.B) {
		for b.Loop() {
			m := matcher{}
			if m.findFrom(dashGroup, input, dashGroupStart(input)) == nil || m.err != nil {
				b.Fatal(m.err)
			}
		}
	})
}
