//go:build !loop

package main

import (
	"encoding/json"
	"strings"

	"github.com/extism/go-pdk"
)

type scoreInput struct {
	Title       string   `json:"title"`
	Candidates  []string `json:"candidates"`
}

type scoreOutput struct {
	Idx  int `json:"idx"`
	Dist int `json:"dist"`
}

//export score_subtitles
func scoreSubtitles() int32 {
	in := pdk.InputJSON[scoreInput]()
	title := strings.ToLower(in.Title)
	bestIdx := 0
	bestDist := 1 << 30
	for i, c := range in.Candidates {
		d := levenshtein(title, strings.ToLower(c))
		if d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	out, _ := json.Marshal(scoreOutput{Idx: bestIdx, Dist: bestDist})
	pdk.OutputString(string(out))
	return 0
}

func levenshtein(a, b string) int {
	aa := []byte(a)
	bb := []byte(b)
	prev := make([]int, len(bb)+1)
	curr := make([]int, len(bb)+1)
	for j := range bb {
		prev[j+1] = j + 1
	}
	for i, ca := range aa {
		curr[0] = i + 1
		for j, cb := range bb {
			cost := 1
			if ca == cb {
				cost = 0
			}
			curr[j+1] = min(prev[j+1]+1, min(curr[j]+1, prev[j]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(bb)]
}

func main() {}