package score

import (
	"strings"

	"github.com/agext/levenshtein"
)

// BestCandidate picks the candidate with the smallest Levenshtein distance to
// releaseTitle (case-folded). Returns the index and distance.
func BestCandidate(releaseTitle string, candidates []string) (bestIdx int, bestDist int) {
	title := strings.ToLower(releaseTitle)
	bestIdx = -1
	bestDist = 1 << 30
	for i, c := range candidates {
		d := levenshtein.ComputeDistance(title, strings.ToLower(c), nil)
		if d < bestDist {
			bestDist = d
			bestIdx = i
		}
	}
	return bestIdx, bestDist
}