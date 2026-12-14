package movie

import (
	"strings"
	"testing"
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
	if _, err := normalizeBlocks(`\p{IsImaginaryBlock}`); err == nil {
		t.Fatal("accepted an unknown block")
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
