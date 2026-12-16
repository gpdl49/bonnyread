package fixtures

import (
	"fmt"
	"strings"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/score"
)

// ReleaseTitle is the synthetic movie title used across benchmarks.
const ReleaseTitle = "Dune Part Two 2024 2160p UHD BluRay HDR10"

// Candidates returns n synthetic subtitle file names derived from the release title.
func Candidates(n int) []string {
	base := []string{
		"Dune Part Two",
		"Dune Part Two 2024",
		"Dune.Part.Two.2024.2160p.UHD.BluRay",
		"dune part two eng",
		"Dune II",
		"Wrong Movie 1999",
		"Dunne Part Two",
		"Dune Part One",
		"Dune Part Two HDR",
		"Dune.Part.Two.2024.FRENCH",
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, fmt.Sprintf("%s.%04d.srt", base[i%len(base)], i))
	}
	return out
}

// ScorePayloadLine builds the newline payload for custom ABI guests.
func ScorePayloadLine(title string, candidates []string) []byte {
	var b strings.Builder
	b.WriteString(title)
	b.WriteByte('\n')
	for _, c := range candidates {
		b.WriteString(c)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// ScorePayloadJSON builds JSON for Extism guests.
func ScorePayloadJSON(title string, candidates []string) []byte {
	var b strings.Builder
	b.WriteString(`{"title":`)
	writeJSONString(&b, title)
	b.WriteString(`,"candidates":[`)
	for i, c := range candidates {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSONString(&b, c)
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

// HostReference scores on the Go host for parity checks.
func HostReference(title string, candidates []string) (int, int) {
	return score.BestCandidate(title, candidates)
}