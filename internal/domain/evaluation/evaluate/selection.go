package evaluate

import (
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

// TVSelection is the stage 6 result. A selected Accept can proceed to grab;
// a selected Defer reserves its full payload for this pass. Fallback marks
// a candidate to retain for re-evaluation and preserves its stage 5 verdict.
type TVSelection struct {
	Decision Decision
	Selected bool
	Fallback bool
}

// SelectTV runs stage 6 for one TitleSlot. Both inputs use the same current
// snapshot and resolved policies. Holds are the stage 5 decisions obtained
// by re-evaluating pending releases. A batch decision replaces an existing
// hold for the same release id, including when the new verdict is Reject.
// Release IDs must be unique across indexers within a TitleSlot, and each
// input must have at most one decision per id. The result is best-ranked
// first and omits rejections and decisions without TV gain.
//
// A nonpositive node budget uses rank.DefaultNodeBudget per component.
func SelectTV(batch, holds []Decision, nodeBudget int) []TVSelection {
	batchIDs := make(map[string]bool, len(batch))
	var decisions []Decision
	var candidates []rank.TVCandidate
	add := func(d Decision) {
		if (d.Verdict != Accept && d.Verdict != Deferred) || len(d.Gain) == 0 || len(d.Episodes) == 0 {
			return
		}
		decisions = append(decisions, d)
		candidates = append(candidates, rank.TVCandidate{Key: d.Key, Season: d.Season, Items: d.Episodes, Gain: d.Gain})
	}
	for _, d := range batch {
		batchIDs[d.ReleaseID] = true
		add(d)
	}
	for _, d := range holds {
		if !batchIDs[d.ReleaseID] {
			add(d)
		}
	}

	placements, fallbacks := rank.SelectTV(candidates, nodeBudget)
	if fallbacks > 0 {
		metrics.Default.ObserveSelectionFallback(fallbacks)
	}

	keys := make([]rank.Key, len(decisions))
	for i, d := range decisions {
		keys[i] = d.Key
	}
	out := make([]TVSelection, 0, len(decisions))
	for _, order := range rank.Order(keys, rank.TVKeys) {
		i := order.Index
		d, placement := decisions[i], placements[i]
		d.SelectionFallback = placement.UsedGreedy
		fallback := placement.DominatedBy >= 0 || (!placement.Selected && d.Verdict == Accept)
		if fallback {
			d.Findings = slices.Clone(d.Findings)
			if d.Verdict == Accept {
				d.Findings = append(d.Findings, selectionFindings(d, decisions, placement.Blockers)...)
			}
			if placement.DominatedBy >= 0 {
				winner := decisions[placement.DominatedBy]
				_, key := rank.Compare(winner.Key, d.Key, rank.TVKeys)
				d.Findings = append(d.Findings, selectionFinding(DominatedBy, map[string]any{
					"release_ids": []string{winner.Key.ReleaseID}, "first_differing_key": key,
					"coverage_self": len(d.Gain), "coverage_winner": len(winner.Gain),
				}))
			}
		}
		out = append(out, TVSelection{Decision: d, Selected: placement.Selected, Fallback: fallback})
	}
	return out
}

func selectionFindings(d Decision, decisions []Decision, blockers []int) []Finding {
	// The comparison is against the selected releases this candidate would
	// displace. Other selected releases could coexist with either choice.
	ids := make([]string, 0, len(blockers))
	var heldBy []string
	var best rank.Key
	coverage := 0
	for i, blocker := range blockers {
		winner := decisions[blocker]
		coverage += len(winner.Gain)
		ids = append(ids, winner.Key.ReleaseID)
		if winner.Verdict == Deferred {
			heldBy = append(heldBy, winner.Key.ReleaseID)
		}
		if comparison, _ := rank.Compare(winner.Key, best, rank.TVKeys); i == 0 || comparison > 0 {
			best = winner.Key
		}
	}
	slices.Sort(ids)
	slices.Sort(heldBy)

	key := rank.Coverage
	if coverage == len(d.Gain) {
		if _, key = rank.Compare(best, d.Key, rank.TVKeys); key == "" {
			key = rank.ReleaseID
			if len(blockers) > 1 {
				key = "combination_length"
			}
		}
	}
	var findings []Finding
	if len(heldBy) > 0 {
		findings = append(findings, selectionFinding(HeldBy, map[string]any{"release_ids": heldBy}))
	}
	return append(findings, selectionFinding(SupersededBy, map[string]any{
		"release_ids": ids, "coverage_self": len(d.Gain), "coverage_winner": coverage, "first_differing_key": key,
	}))
}

func selectionFinding(code Code, params map[string]any) Finding {
	return Finding{Stage: StageSelection, Code: code, Outcome: Defer, Params: params}
}
