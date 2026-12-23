package merge

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func values(t testing.TB, raw map[string]string) map[string]Value {
	t.Helper()
	out := make(map[string]Value, len(raw))
	for path, v := range raw {
		out[path] = val(t, v)
	}
	return out
}

func mustEdit(t testing.TB, a Aggregate, layer Layer, upstream map[string]Value, patches []Patch, candidate map[string]Value) EditResult {
	t.Helper()
	result, err := Edit(a, layer, upstream, patches, candidate)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func with(m map[string]Value, path string, v Value) map[string]Value {
	out := maps.Clone(m)
	if v.IsAbsent() {
		delete(out, path)
	} else {
		out[path] = v
	}
	return out
}

// TestEditPaths covers one changed path at a time, for every path kind, with
// no draft below (PRF-033, PRF-035).
func TestEditPaths(t *testing.T) {
	upstream := values(t, map[string]string{
		scorePath:                 "-1000",
		"upgrade_until_score":     "500",
		"items":                   `[{"name":"A"},{"name":"B"}]`,
		"tags[hdr]":               "true",
		"language":                `"en"`,
		"name":                    `"P"`,
		"upgrades_allowed":        "true",
		"upgrade_score_increment": "1",
	})
	tests := []struct {
		name, path, value string
		op                Op
		base              string
	}{
		{"set a field", "upgrade_until_score", "900", OpSet, "500"},
		{"set a score", scorePath, "0", OpSet, "-1000"},
		{"add a domain score", "scores[7][movie]", "50", OpAdd, ""},
		{"remove a score", scorePath, "", OpRemove, "-1000"},
		{"set the whole item list", "items", `[{"name":"B"},{"name":"A"}]`, OpSet, `[{"name":"A"},{"name":"B"}]`},
		{"add a tag", "tags[4k]", "true", OpAdd, ""},
		{"remove a tag", "tags[hdr]", "", OpRemove, "true"},
		{"unset an optional field", "language", "null", OpSet, `"en"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			candidate := with(upstream, tt.path, val(t, tt.value))
			result := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, nil, candidate)
			want := patch(t, LayerLocal, tt.op, tt.path, tt.base, tt.value)
			if !reflect.DeepEqual(result, EditResult{Patches: []Patch{want}}) {
				t.Fatalf("result = %+v, want the single patch %+v", result, want)
			}
			merged := mustMerge(t, upstream, result.Patches, StrategyAsk)
			if !maps.Equal(merged.Effective, candidate) || merged.Outcomes[0].Class != ClassClean {
				t.Errorf("re-merge = %+v, want the candidate %v", merged, candidate)
			}
		})
	}
}

func TestEditMembers(t *testing.T) {
	upstream := values(t, map[string]string{
		"conditions[HDR]":         `{"type":"source","negate":false}`,
		"include_in_rename":       "false",
		"tests[Movie.2020|movie]": `{"expect":true}`,
	})
	candidate := values(t, map[string]string{
		"conditions[HDR]":   `{"type":"source","negate":true}`,
		"conditions[DV]":    `{"type":"source","negate":false}`,
		"include_in_rename": "false",
	})
	result := mustEdit(t, AggregateCustomFormat, LayerLocal, upstream, nil, candidate)
	want := []Patch{
		patch(t, LayerLocal, OpAdd, "conditions[DV]", "", `{"type":"source","negate":false}`),
		patch(t, LayerLocal, OpSet, "conditions[HDR]", `{"type":"source","negate":false}`, `{"type":"source","negate":true}`),
		patch(t, LayerLocal, OpRemove, "tests[Movie.2020|movie]", `{"expect":true}`, ""),
	}
	if !reflect.DeepEqual(result, EditResult{Patches: want}) {
		t.Errorf("result = %+v", result)
	}
}

// An existing patch takes the new value and keeps its base; a value equal to
// the base cancels it out; a candidate equal to the state below the layer
// removes it (PRF-035).
func TestEditExistingPatch(t *testing.T) {
	upstream := at(scorePath, val(t, "-1000"))
	old := patch(t, LayerLocal, OpSet, scorePath, "-1000", "0")
	updated := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{old}, at(scorePath, val(t, "25")))
	want := old
	want.Value = val(t, "25")
	if !reflect.DeepEqual(updated, EditResult{Patches: []Patch{want}}) {
		t.Errorf("update: %+v", updated)
	}
	cancelled := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{old}, upstream)
	if !reflect.DeepEqual(cancelled, EditResult{Deleted: []Patch{old}}) {
		t.Errorf("cancel-out: %+v", cancelled)
	}
	removed := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{old}, map[string]Value{})
	wantRemove := old
	wantRemove.Op, wantRemove.Value = OpRemove, Absent
	if !reflect.DeepEqual(removed, EditResult{Patches: []Patch{wantRemove}}) {
		t.Errorf("remove: %+v", removed)
	}
	unchanged := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{old}, at(scorePath, old.Value))
	if !reflect.DeepEqual(unchanged, EditResult{Patches: []Patch{old}}) {
		t.Errorf("unchanged: %+v", unchanged)
	}
}

// A pending patch keeps its base and conflict when its value changes, so only
// the user's resolution ends the conflict (PRF-042).
func TestEditPendingPatch(t *testing.T) {
	p := patch(t, LayerLocal, OpSet, scorePath, "-1000", "0")
	upstream := at(scorePath, val(t, "-2000"))
	pending := mustMerge(t, upstream, []Patch{p}, StrategyAsk).Outcomes[0].Patch

	result := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{pending}, at(scorePath, val(t, "10")))
	want := pending
	want.Value = val(t, "10")
	if !reflect.DeepEqual(result, EditResult{Patches: []Patch{want}}) {
		t.Errorf("new value: %+v", result)
	}
	// Taking the upstream value in the editor drops the patch, like take.
	taken := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{pending}, upstream)
	if !reflect.DeepEqual(taken, EditResult{Deleted: []Patch{pending}}) {
		t.Errorf("upstream value: %+v", taken)
	}
	// Setting the old base cancels the patch out, so upstream shows through.
	based := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{pending}, at(scorePath, p.Base))
	if !reflect.DeepEqual(based, EditResult{Deleted: []Patch{pending}, Shadowed: []string{scorePath}}) {
		t.Errorf("old base: %+v", based)
	}
}

// A local write diffs against upstream plus the draft layer, with base =
// the upstream value, not the draft value (PRF-035, PRF-036).
func TestEditLocalOverDraft(t *testing.T) {
	upstream := at(scorePath, val(t, "1"))
	draft := patch(t, LayerDraft, OpSet, scorePath, "1", "2")
	draft.State = StatePending

	same := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{draft}, at(scorePath, draft.Value))
	if !reflect.DeepEqual(same, EditResult{}) {
		t.Errorf("candidate equals the draft: %+v", same)
	}
	created := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{draft}, at(scorePath, val(t, "3")))
	if want := patch(t, LayerLocal, OpSet, scorePath, "1", "3"); !reflect.DeepEqual(created, EditResult{Patches: []Patch{want}}) {
		t.Errorf("new local value: %+v", created)
	}
	merged := mustMerge(t, upstream, append([]Patch{draft}, created.Patches...), StrategyAsk)
	if merged.Effective[scorePath] != val(t, "3") {
		t.Errorf("re-merge: %v", merged.Effective)
	}
	// Local cannot express the upstream value over a draft: a patch equal to
	// its base is never kept, so the draft shows through and is reported.
	shadowed := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{draft}, upstream)
	if !reflect.DeepEqual(shadowed, EditResult{Shadowed: []string{scorePath}}) {
		t.Errorf("upstream value over a draft: %+v", shadowed)
	}
	local := patch(t, LayerLocal, OpSet, scorePath, "1", "3")
	cancelled := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, []Patch{draft, local}, upstream)
	if !reflect.DeepEqual(cancelled, EditResult{Deleted: []Patch{local}, Shadowed: []string{scorePath}}) {
		t.Errorf("cancel-out over a draft: %+v", cancelled)
	}
}

// A draft write diffs against upstream only and leaves local patches alone.
func TestEditDraftIgnoresLocal(t *testing.T) {
	upstream := at(scorePath, val(t, "1"))
	local := patch(t, LayerLocal, OpSet, scorePath, "1", "3")
	result := mustEdit(t, AggregateQualityProfile, LayerDraft, upstream, []Patch{local}, at(scorePath, val(t, "2")))
	if want := patch(t, LayerDraft, OpSet, scorePath, "1", "2"); !reflect.DeepEqual(result, EditResult{Patches: []Patch{want}}) {
		t.Errorf("result = %+v", result)
	}
}

// The result does not depend on input order, the inputs are not modified, and
// editing again with the same candidate changes nothing.
func TestEditIsDeterministicAndIdempotent(t *testing.T) {
	upstream := values(t, map[string]string{
		scorePath: "-1000", "scores[8][*]": "5", "upgrade_until_score": "500", "tags[hdr]": "true",
	})
	patches := []Patch{
		patch(t, LayerDraft, OpSet, "upgrade_until_score", "500", "600"),
		patch(t, LayerLocal, OpSet, scorePath, "-1000", "0"),
		patch(t, LayerLocal, OpRemove, "tags[hdr]", "true", ""),
		patch(t, LayerLocal, OpSet, "scores[8][*]", "5", "6"),
	}
	candidate := values(t, map[string]string{
		scorePath: "-1000", "scores[8][*]": "7", "scores[9][tv]": "1", "upgrade_until_score": "700", "tags[sdr]": "true",
	})
	upstreamCopy, patchesCopy, candidateCopy := maps.Clone(upstream), slices.Clone(patches), maps.Clone(candidate)

	result := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, patches, candidate)
	for i := range 4 {
		shuffled := slices.Clone(patches)
		slices.Reverse(shuffled)
		shuffled[0], shuffled[i] = shuffled[i], shuffled[0]
		if again := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, shuffled, candidate); !reflect.DeepEqual(again, result) {
			t.Fatalf("order %d: %+v, want %+v", i, again, result)
		}
	}
	if !maps.Equal(upstream, upstreamCopy) || !slices.Equal(patches, patchesCopy) || !maps.Equal(candidate, candidateCopy) {
		t.Error("Edit modified its input")
	}
	want := EditResult{
		Patches: []Patch{
			patch(t, LayerLocal, OpSet, "scores[8][*]", "5", "7"),
			patch(t, LayerLocal, OpAdd, "scores[9][tv]", "", "1"),
			patch(t, LayerLocal, OpAdd, "tags[sdr]", "", "true"),
			patch(t, LayerLocal, OpRemove, "tags[hdr]", "true", ""),
			patch(t, LayerLocal, OpSet, "upgrade_until_score", "500", "700"),
		},
		Deleted: []Patch{patches[1]},
	}
	slices.SortFunc(want.Patches, func(a, b Patch) int { return strings.Compare(a.Path, b.Path) })
	if !reflect.DeepEqual(result, want) {
		t.Errorf("result = %+v\nwant %+v", result, want)
	}
	stored := append([]Patch{patches[0]}, result.Patches...)
	merged := mustMerge(t, upstream, stored, StrategyAsk)
	if !maps.Equal(merged.Effective, candidate) {
		t.Errorf("re-merge = %v, want %v", merged.Effective, candidate)
	}
	if again := mustEdit(t, AggregateQualityProfile, LayerLocal, upstream, stored, candidate); !reflect.DeepEqual(again, EditResult{Patches: result.Patches}) {
		t.Errorf("second edit: %+v", again)
	}
}

func TestEditRejects(t *testing.T) {
	upstream := values(t, map[string]string{"upgrade_until_score": "500"})
	tests := []struct {
		name      string
		layer     Layer
		patches   []Patch
		candidate map[string]string
	}{
		{"unknown layer", "upstream", nil, map[string]string{"upgrade_until_score": "500"}},
		{"unknown path", LayerLocal, nil, map[string]string{"upgrade_until_score": "500", "bogus": "1"}},
		{"non-canonical path", LayerLocal, nil, map[string]string{"upgrade_until_score": "500", "scores[07][*]": "1"}},
		{"entity path", LayerLocal, nil, map[string]string{"upgrade_until_score": "500", "create": "{}"}},
		{"removed field", LayerLocal, nil, map[string]string{}},
		{"wrong value type", LayerLocal, nil, map[string]string{"upgrade_until_score": `"high"`}},
		{"entity patch", LayerLocal, []Patch{{Layer: LayerLocal, Op: OpDelete, Path: "delete", State: StateActive}}, map[string]string{"upgrade_until_score": "500"}},
		{"duplicate patches", LayerLocal, []Patch{
			patch(t, LayerLocal, OpSet, "upgrade_until_score", "500", "1"),
			patch(t, LayerLocal, OpSet, "upgrade_until_score", "500", "2"),
		}, map[string]string{"upgrade_until_score": "500"}},
		{"invalid stored patch", LayerLocal, []Patch{patch(t, LayerLocal, OpAdd, "upgrade_until_score", "500", "1")}, map[string]string{"upgrade_until_score": "500"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Edit(AggregateQualityProfile, tt.layer, upstream, tt.patches, values(t, tt.candidate))
			if !errors.Is(err, ErrInvalidPatch) {
				t.Errorf("error = %v, want ErrInvalidPatch", err)
			}
		})
	}
}
