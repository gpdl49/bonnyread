package rank

import (
	"cmp"
	"fmt"
	"slices"
)

// DefaultNodeBudget is the exact search limit for each overlap component (EVL-086).
const DefaultNodeBudget = 10_000

// TVCandidate is the rank and episode coverage of an accepted or deferred
// release in one TitleSlot. Items and Gain are sorted distinct episode
// numbers within Season. Gain is a nonempty subset of Items.
type TVCandidate struct {
	Key    Key
	Season int
	Items  []int
	Gain   []int
}

// TVPlacement is the selection result for the candidate at the same input
// index. Blockers are the input indices of the selected overlapping releases.
type TVPlacement struct {
	Selected    bool
	DominatedBy int // -1 when undominated
	Blockers    []int
	UsedGreedy  bool
}

type episode struct {
	season, number int
}

// SelectTV selects within one TitleSlot (EVL-083–086). It returns a placement
// per input and the number of components that used greedy selection.
// Release ids must be unique within the supplied candidates.
func SelectTV(candidates []TVCandidate, nodeBudget int) ([]TVPlacement, int) {
	if nodeBudget <= 0 {
		nodeBudget = DefaultNodeBudget
	}
	order := make([]int, len(candidates))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(a, b int) int {
		return compareBestFirst(candidates[a].Key, candidates[b].Key, TVKeys)
	})

	out := make([]TVPlacement, len(candidates))
	groups := make(map[string][]int)
	undominated := make([]int, 0, len(candidates))
	for _, i := range order {
		candidate := candidates[i]
		// Sorting above lets us find the best surviving dominator directly.
		group := fmt.Sprint(candidate.Season, candidate.Items)
		out[i].DominatedBy = -1
		for _, j := range groups[group] {
			other := candidates[j]
			if comparison, _ := Compare(other.Key, candidate.Key, TVKeys); comparison == 0 {
				break // Later candidates in this group have the same rank.
			}
			if containsAll(other.Gain, candidate.Gain) {
				out[i].DominatedBy = j
				break
			}
		}
		if out[i].DominatedBy == -1 {
			groups[group] = append(groups[group], i)
			undominated = append(undominated, i)
		}
	}

	selectedItems := make(map[episode]int)
	fallbacks := 0
	for _, component := range components(candidates, undominated) {
		winners, greedy := solve(candidates, component, nodeBudget)
		if greedy {
			fallbacks++
		}
		for _, i := range component {
			out[i].UsedGreedy = greedy
		}
		for _, i := range winners {
			out[i].Selected = true
			for _, n := range candidates[i].Items {
				selectedItems[episode{candidates[i].Season, n}] = i
			}
		}
	}

	for _, i := range order {
		p := &out[i]
		if p.Selected {
			continue
		}
		if p.DominatedBy >= 0 {
			p.UsedGreedy = out[p.DominatedBy].UsedGreedy
		}
		for _, n := range candidates[i].Items {
			if winner, ok := selectedItems[episode{candidates[i].Season, n}]; ok {
				p.Blockers = append(p.Blockers, winner)
			}
		}
		slices.Sort(p.Blockers)
		p.Blockers = slices.Compact(p.Blockers)
	}
	return out, fallbacks
}

func containsAll(superset, subset []int) bool {
	for _, item := range subset {
		for len(superset) > 0 && superset[0] < item {
			superset = superset[1:]
		}
		if len(superset) == 0 || superset[0] != item {
			return false
		}
		superset = superset[1:]
	}
	return true
}

// components connects candidates through payload overlap, including episodes
// outside a pack's gain. Each episode needs only one representative.
func components(candidates []TVCandidate, order []int) [][]int {
	parent := make([]int, len(candidates))
	for i := range parent {
		parent[i] = i
	}
	root := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	owners := make(map[episode]int)
	for _, i := range order {
		for _, n := range candidates[i].Items {
			item := episode{candidates[i].Season, n}
			if owner, ok := owners[item]; ok {
				parent[root(i)] = root(owner)
			} else {
				owners[item] = i
			}
		}
	}
	groups := make(map[int]int)
	var result [][]int
	for _, i := range order {
		r := root(i)
		group, ok := groups[r]
		if !ok {
			group = len(result)
			groups[r] = group
			result = append(result, nil)
		}
		result[group] = append(result[group], i)
	}
	return result
}

func fits(candidate TVCandidate, occupied map[episode]bool) bool {
	for _, n := range candidate.Items {
		if occupied[episode{candidate.Season, n}] {
			return false
		}
	}
	return true
}

func mark(candidate TVCandidate, occupied map[episode]bool, used bool) {
	for _, n := range candidate.Items {
		occupied[episode{candidate.Season, n}] = used
	}
}

// solve explores inclusion and exclusion in rank order. Feasible sets have
// disjoint payloads, so their gains are disjoint and their counts add.
func solve(candidates []TVCandidate, component []int, budget int) ([]int, bool) {
	suffixGain := make([]int, len(component)+1)
	for i := len(component) - 1; i >= 0; i-- {
		suffixGain[i] = suffixGain[i+1] + len(candidates[component[i]].Gain)
	}
	var chosen, best []int
	bestGain := 0
	occupied := make(map[episode]bool)
	var search func(position, gain int) bool
	search = func(position, gain int) bool {
		if budget == 0 {
			return false
		}
		budget--
		if gain+suffixGain[position] < bestGain {
			return true
		}
		if position == len(component) {
			if gain > bestGain || (gain == bestGain && compareCombinations(candidates, chosen, best) > 0) {
				bestGain = gain
				best = append(best[:0], chosen...)
			}
			return true
		}
		i := component[position]
		candidate := candidates[i]
		if fits(candidate, occupied) {
			mark(candidate, occupied, true)
			chosen = append(chosen, i)
			if !search(position+1, gain+len(candidate.Gain)) {
				return false
			}
			chosen = chosen[:len(chosen)-1]
			mark(candidate, occupied, false)
		}
		return search(position+1, gain)
	}
	if search(0, 0) {
		return best, false
	}

	// With disjoint payloads, the new gain of each compatible candidate
	// stays constant. One scan by descending gain is the repeated greedy rule.
	order := slices.Clone(component)
	slices.SortStableFunc(order, func(a, b int) int {
		return cmp.Compare(len(candidates[b].Gain), len(candidates[a].Gain))
	})
	clear(occupied)
	best = best[:0]
	for _, i := range order {
		if fits(candidates[i], occupied) {
			best = append(best, i)
			mark(candidates[i], occupied, true)
		}
	}
	return best, true
}

func compareCombinations(candidates []TVCandidate, a, b []int) int {
	for i := range min(len(a), len(b)) {
		if comparison, _ := Compare(candidates[a[i]].Key, candidates[b[i]].Key, TVKeys); comparison != 0 {
			return comparison
		}
	}
	if comparison := cmp.Compare(len(b), len(a)); comparison != 0 {
		return comparison
	}

	// Comparing sorted IDs separately prevents a tied top-ranked pair from
	// deciding the result before the remaining rank keys have been compared.
	aIDs, bIDs := make([]string, len(a)), make([]string, len(b))
	for i := range a {
		aIDs[i], bIDs[i] = candidates[a[i]].Key.ReleaseID, candidates[b[i]].Key.ReleaseID
	}
	slices.Sort(aIDs)
	slices.Sort(bIDs)
	return slices.Compare(bIDs, aIDs)
}
