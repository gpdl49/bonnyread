// Package fixtures holds the synthetic subtitle-scoring workload and guest
// loading helpers shared by the measurements.
package fixtures

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// ReleaseTitle is the synthetic release the candidates are scored against.
const ReleaseTitle = "Dune.Part.Two.2024.2160p.UHD.BluRay.x265.HDR10-GROUP"

// Candidates returns n synthetic subtitle file names.
func Candidates(n int) []string {
	base := []string{
		"Dune.Part.Two.2024.2160p.UHD.BluRay.x265-GROUP.en",
		"Dune Part Two 2024 1080p WEB-DL",
		"dune.part.two.2024.eng.forced",
		"Dune.Part.One.2021.2160p.BluRay",
		"Dune II (2024) English SDH",
		"Wrong.Movie.1999.DVDRip",
		"Dunne.Part.Two.2024.720p",
		"Dune.Part.Two.2024.FRENCH.1080p",
		"Dune.Part.Two.2024.2160p.WEB.H265-OTHER",
		"Arrival.2016.1080p.BluRay",
	}
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("%s.%04d.srt", base[i%len(base)], i)
	}
	return out
}

// ScoreRequest is the JSON input both guests take.
type ScoreRequest struct {
	Title      string   `json:"title"`
	Candidates []string `json:"candidates"`
}

// ScoreResult is the JSON output both guests return.
type ScoreResult struct {
	Index    int `json:"index"`
	Distance int `json:"distance"`
	Scored   int `json:"scored"`
}

// ScorePayload is the JSON request for n candidates.
func ScorePayload(n int) []byte {
	b, err := json.Marshal(ScoreRequest{Title: ReleaseTitle, Candidates: Candidates(n)})
	if err != nil {
		panic(err)
	}
	return b
}

// ScorePayloads returns n single-candidate requests (the fine-grained shape).
func ScorePayloads(n int) [][]byte {
	out := make([][]byte, n)
	for i, c := range Candidates(n) {
		b, err := json.Marshal(ScoreRequest{Title: ReleaseTitle, Candidates: []string{c}})
		if err != nil {
			panic(err)
		}
		out[i] = b
	}
	return out
}

// Guest reads testdata/wasm/<name>.wasm produced by scripts/build-guests.sh.
func Guest(name string) ([]byte, error) {
	_, file, _, _ := runtime.Caller(0)
	path := filepath.Join(filepath.Dir(file), "..", "..", "testdata", "wasm", name+".wasm")
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w (run ./scripts/build-guests.sh)", err)
	}
	return b, nil
}

// NativeBest is the host-side Go reference for the guests' scoring function
// (same algorithm as guest/internal/score).
func NativeBest(title string, candidates []string) ScoreResult {
	t := lower(title)
	r := ScoreResult{Index: -1, Distance: 1 << 30, Scored: len(candidates)}
	prev := make([]int, 0, 128)
	curr := make([]int, 0, 128)
	for i, c := range candidates {
		var d int
		d, prev, curr = levenshtein(t, lower(c), prev, curr)
		if d < r.Distance {
			r.Index, r.Distance = i, d
		}
	}
	return r
}

func lower(s string) []byte {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return b
}

func levenshtein(a, b []byte, prev, curr []int) (int, []int, []int) {
	prev = prev[:0]
	curr = curr[:0]
	for j := 0; j <= len(b); j++ {
		prev = append(prev, j)
		curr = append(curr, 0)
	}
	for i, ca := range a {
		curr[0] = i + 1
		for j, cb := range b {
			cost := 1
			if ca == cb {
				cost = 0
			}
			curr[j+1] = min(prev[j+1]+1, curr[j]+1, prev[j]+cost)
		}
		prev, curr = curr, prev
	}
	return prev[len(b)], prev, curr
}
