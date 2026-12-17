// Package score is the synthetic subtitle-scoring workload shared by both
// guests so the comparison measures the ABI, not the algorithm.
package score

// Result is the JSON shape both guests return.
type Result struct {
	Index    int `json:"index"`
	Distance int `json:"distance"`
	Scored   int `json:"scored"`
}

// Best returns the candidate with the smallest case-insensitive Levenshtein
// distance to title. Index is -1 when candidates is empty.
func Best(title string, candidates []string) Result {
	t := lower(title)
	r := Result{Index: -1, Distance: 1 << 30, Scored: len(candidates)}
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
