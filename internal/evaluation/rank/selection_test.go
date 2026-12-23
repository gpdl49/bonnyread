package rank

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

func candidate(id string, score int, items ...int) TVCandidate {
	return TVCandidate{Key: Key{ReleaseID: id, Score: score}, Season: 1, Items: items, Gain: items}
}

func selectedIDs(candidates []TVCandidate, placements []TVPlacement) []string {
	var ids []string
	for i, p := range placements {
		if p.Selected {
			ids = append(ids, candidates[i].Key.ReleaseID)
		}
	}
	slices.Sort(ids)
	return ids
}

func TestSelectTVCombinationTies(t *testing.T) {
	a := candidate("a", 10, 1, 2)
	b := candidate("b", 10, 1, 3)
	c := candidate("c", 1, 3)
	d := candidate("d", 2, 2)
	for _, tt := range []struct {
		name       string
		candidates []TVCandidate
		want       []string
	}{
		{"remaining rank before top release id", []TVCandidate{a, b, c, d}, []string{"b", "d"}},
		{"IDs compared separately from rank order", []TVCandidate{
			candidate("a", 3, 2), candidate("b", 10, 1, 2),
			candidate("c", 3, 3), candidate("z", 10, 1, 3),
		}, []string{"a", "z"}},
		{"shorter equal rank prefix", []TVCandidate{candidate("z", 10, 1, 2), candidate("a", 10, 1), candidate("single", 0, 2)}, []string{"z"}},
		{"equal keys leave candidates undominated", []TVCandidate{a, candidate("b", 10, 1, 2)}, []string{"a"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, fallbacks := SelectTV(tt.candidates, 0)
			if got := selectedIDs(tt.candidates, out); !slices.Equal(got, tt.want) || fallbacks != 0 {
				t.Fatalf("selected %v, fallback components %d, want %v", got, fallbacks, tt.want)
			}
			for _, p := range out {
				if p.DominatedBy >= 0 {
					t.Fatalf("unexpected dominance: %+v", p)
				}
			}
		})
	}
}

func TestSelectTVDominance(t *testing.T) {
	a := candidate("a", 5, 1, 2, 3)
	a.Gain = []int{1, 2}
	b := candidate("b", 4, 1, 2, 3)
	b.Gain = []int{1}
	c := candidate("c", 3, 1, 2, 3)
	c.Gain = []int{2, 3}
	d := candidate("d", 2, 1, 2)
	candidates := []TVCandidate{b, c, a, d}
	out, _ := SelectTV(candidates, 0)
	if !out[2].Selected || out[0].DominatedBy != 2 || out[1].DominatedBy != -1 || out[3].DominatedBy != -1 {
		t.Fatalf("placements = %+v", out)
	}
}

func TestSelectTVBudgetIsPerComponent(t *testing.T) {
	// The greedy pick gains three, but the two smaller picks gain four.
	all := []TVCandidate{candidate("greedy", 1, 2, 3, 4), candidate("left", 1, 1, 2), candidate("right", 1, 3, 4)}
	other := candidate("second-season", 1, 1)
	other.Season = 2
	all = append(all, other)

	out, fallbacks := SelectTV(all, 3)
	if got := selectedIDs(all, out); !slices.Equal(got, []string{"greedy", "second-season"}) || fallbacks != 1 {
		t.Fatalf("selected %v, fallback components %d", got, fallbacks)
	}
	if !out[0].UsedGreedy || !out[1].UsedGreedy || !out[2].UsedGreedy || out[3].UsedGreedy {
		t.Fatalf("unexpected fallback placements %+v", out)
	}
	out, fallbacks = SelectTV(all, 0)
	if got := selectedIDs(all, out); !slices.Equal(got, []string{"left", "right", "second-season"}) || fallbacks != 0 {
		t.Fatalf("selected %v, fallback components %d", got, fallbacks)
	}
}

func TestSelectTVBruteForce(t *testing.T) {
	random := rand.New(rand.NewPCG(811, 889))
	for trial := range 400 {
		// A low-ranked bridge keeps the generated instance in one component.
		// The oracle sees every candidate, including any dominated ones.
		all := []TVCandidate{candidate("bridge", -1, 1, 2, 3, 4, 5, 6)}
		all[0].Gain = []int{1}
		for i := range 1 + random.IntN(9) {
			entry := candidate(fmt.Sprintf("r%02d", i), random.IntN(4))
			for e := 1; e <= 6; e++ {
				if random.IntN(2) == 0 {
					entry.Items = append(entry.Items, e)
					if random.IntN(2) == 0 {
						entry.Gain = append(entry.Gain, e)
					}
				}
			}
			if len(entry.Items) == 0 {
				entry.Items = []int{1}
			}
			if len(entry.Gain) == 0 {
				entry.Gain = entry.Items[:1]
			}
			all = append(all, entry)
		}
		want := bruteForceTV(all)
		for range 3 {
			random.Shuffle(len(all), func(a, b int) { all[a], all[b] = all[b], all[a] })
			out, fallbacks := SelectTV(all, 0)
			if got := selectedIDs(all, out); !slices.Equal(got, want) || fallbacks != 0 {
				t.Fatalf("trial %d selected %v, want %v; fallbacks %d; input %+v", trial, got, want, fallbacks, all)
			}
		}
	}
}

// bruteForceTV explicitly enumerates full subsets, checks set intersections
// and compares an independently constructed objective. Generated keys differ
// only in score and id so the oracle never calls the production comparer.
func bruteForceTV(all []TVCandidate) []string {
	type objective struct {
		coverage int
		scores   []int
		ids      []string
	}
	var best objective
	for subset := range 1 << len(all) {
		payload, gain := map[int]bool{}, map[int]bool{}
		var trial objective
		feasible := true
		for i, c := range all {
			if subset&(1<<i) == 0 {
				continue
			}
			for _, e := range c.Items {
				if payload[e] {
					feasible = false
				}
				payload[e] = true
			}
			for _, e := range c.Gain {
				gain[e] = true
			}
			trial.scores = append(trial.scores, c.Key.Score)
			trial.ids = append(trial.ids, c.Key.ReleaseID)
		}
		if !feasible {
			continue
		}
		trial.coverage = len(gain)
		slices.Sort(trial.scores)
		slices.Reverse(trial.scores)
		slices.Sort(trial.ids)

		if trial.coverage < best.coverage {
			continue
		}
		if trial.coverage == best.coverage {
			rankComparison := 0
			for i := range min(len(trial.scores), len(best.scores)) {
				if trial.scores[i] != best.scores[i] {
					rankComparison = trial.scores[i] - best.scores[i]
					break
				}
			}
			if rankComparison == 0 {
				rankComparison = len(best.scores) - len(trial.scores)
			}
			if rankComparison < 0 || (rankComparison == 0 && slices.Compare(trial.ids, best.ids) >= 0) {
				continue
			}
		}
		best = trial
	}
	return best.ids
}

func TestSelectTVGreedyTieBreaks(t *testing.T) {
	all := []TVCandidate{
		candidate("z", 2, 1, 2), candidate("b", 2, 1, 2),
		candidate("a", 1, 1, 2), candidate("other", 10, 4, 5),
	}
	out, fallbacks := SelectTV(all, 1)
	if got := selectedIDs(all, out); !slices.Equal(got, []string{"b", "other"}) || fallbacks != 2 {
		t.Fatalf("selected %v, fallback components %d", got, fallbacks)
	}
}
