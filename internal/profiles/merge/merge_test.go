package merge

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
)

const scorePath = "scores[7][*]"

func val(t testing.TB, raw string) Value {
	t.Helper()
	if raw == "" {
		return Absent
	}
	v, err := ParseValue([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func patch(t testing.TB, layer Layer, op Op, path, base, value string) Patch {
	t.Helper()
	return Patch{Layer: layer, Op: op, Path: path, Base: val(t, base), Value: val(t, value), State: StateActive}
}

func mustMerge(t testing.TB, upstream map[string]Value, patches []Patch, strategy Strategy) Result {
	t.Helper()
	result, err := Merge(upstream, patches, strategy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func at(path string, v Value) map[string]Value {
	if v.IsAbsent() {
		return map[string]Value{}
	}
	return map[string]Value{path: v}
}

// TestMergeStrategies covers PRF-038 and PRF-041 to PRF-043 and the
// walkthrough of 07-profiles §5.5. An empty string is an absent value.
func TestMergeStrategies(t *testing.T) {
	tests := []struct {
		name                  string
		layer                 Layer
		op                    Op
		base, value, upstream string
		strategy              Strategy
		class                 Class
		event                 Event
		effective             string
		deleted, detach       bool
		newBase               string
		pending               bool
	}{
		{name: "clean", layer: LayerLocal, op: OpSet, base: "-1000", value: "0", upstream: "-1000", strategy: StrategyAlign, class: ClassClean, effective: "0", newBase: "-1000"},
		{name: "override rebases", layer: LayerLocal, op: OpSet, base: "-1000", value: "0", upstream: "-2000", strategy: StrategyOverride, class: ClassGuardMismatch, event: EventRebased, effective: "0", newBase: "-2000"},
		{name: "align takes upstream", layer: LayerLocal, op: OpSet, base: "-1000", value: "0", upstream: "-2000", strategy: StrategyAlign, class: ClassGuardMismatch, event: EventAligned, effective: "-2000", deleted: true},
		{name: "ask keeps the user's value", layer: LayerLocal, op: OpSet, base: "-1000", value: "0", upstream: "-2000", strategy: StrategyAsk, class: ClassGuardMismatch, event: EventPending, effective: "0", newBase: "-1000", pending: true},
		{name: "draft asks under override", layer: LayerDraft, op: OpSet, base: "1", value: "2", upstream: "3", strategy: StrategyOverride, class: ClassGuardMismatch, event: EventPending, effective: "2", newBase: "1", pending: true},
		{name: "draft asks under align", layer: LayerDraft, op: OpSet, base: "1", value: "2", upstream: "3", strategy: StrategyAlign, class: ClassGuardMismatch, event: EventPending, effective: "2", newBase: "1", pending: true},
		{name: "missing member under override", layer: LayerLocal, op: OpSet, base: "1", value: "2", strategy: StrategyOverride, class: ClassMissingTarget, effective: "2", newBase: "1", detach: true},
		{name: "missing member under align", layer: LayerLocal, op: OpSet, base: "1", value: "2", strategy: StrategyAlign, class: ClassMissingTarget, event: EventAligned, deleted: true},
		{name: "missing member under ask", layer: LayerLocal, op: OpSet, base: "1", value: "2", strategy: StrategyAsk, class: ClassMissingTarget, event: EventPending, effective: "2", newBase: "1", pending: true, detach: true},
		{name: "added member stays clean", layer: LayerLocal, op: OpAdd, value: "2", strategy: StrategyAlign, class: ClassClean, effective: "2"},
		{name: "added member upstream adds differently", layer: LayerLocal, op: OpAdd, value: "2", upstream: "3", strategy: StrategyOverride, class: ClassGuardMismatch, event: EventRebased, effective: "2", newBase: "3"},
		{name: "removed member stays removed", layer: LayerLocal, op: OpRemove, base: "1", upstream: "1", strategy: StrategyAlign, class: ClassClean, newBase: "1"},
		{name: "removed member upstream changes", layer: LayerLocal, op: OpRemove, base: "1", upstream: "3", strategy: StrategyAlign, class: ClassGuardMismatch, event: EventAligned, effective: "3", deleted: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := patch(t, tt.layer, tt.op, scorePath, tt.base, tt.value)
			upstream := val(t, tt.upstream)
			result := mustMerge(t, at(scorePath, upstream), []Patch{p}, tt.strategy)

			want := Outcome{Patch: p, Class: tt.class, Event: tt.event, Deleted: tt.deleted, NeedsDetach: tt.detach}
			if !tt.deleted {
				want.Patch.Base = val(t, tt.newBase)
			}
			if tt.pending {
				want.Patch.State, want.Patch.Conflict, want.Patch.PendingUpstream = StatePending, tt.class, upstream
			}
			if got := result.Outcomes[0]; got != want {
				t.Errorf("outcome\n got %+v\nwant %+v", got, want)
			}
			if want := at(scorePath, val(t, tt.effective)); !maps.Equal(result.Effective, want) {
				t.Errorf("effective = %v, want %v", result.Effective, want)
			}
		})
	}
}

func TestSatisfiedDeletesUnderEveryStrategy(t *testing.T) {
	for _, strategy := range []Strategy{StrategyOverride, StrategyAlign, StrategyAsk} {
		for _, layer := range []Layer{LayerDraft, LayerLocal} {
			for _, p := range []Patch{
				patch(t, layer, OpSet, scorePath, "-1000", "0"),
				patch(t, layer, OpAdd, scorePath, "", "0"),
				patch(t, layer, OpRemove, scorePath, "-1000", ""),
				// Satisfied is checked before clean (PRF-038).
				patch(t, layer, OpSet, scorePath, "0", "0"),
			} {
				result := mustMerge(t, at(scorePath, p.Value), []Patch{p}, strategy)
				got := result.Outcomes[0]
				if got.Class != ClassSatisfied || !got.Deleted || got.Event != EventSatisfied || got.NeedsDetach {
					t.Errorf("%s %s %s: %+v", strategy, layer, p.Op, got)
				}
				if result.Effective[scorePath] != p.Value {
					t.Errorf("%s %s %s: effective %v", strategy, layer, p.Op, result.Effective)
				}
			}
		}
	}
}

// A change to one path never conflicts with another path (PRF-040), including
// a domain score next to the wildcard score (§5.5).
func TestPathsAreIndependent(t *testing.T) {
	upstream := map[string]Value{scorePath: val(t, "-2000"), "upgrade_until_score": val(t, "500")}
	p := patch(t, LayerLocal, OpSet, "scores[7][movie]", "", "0")
	result := mustMerge(t, upstream, []Patch{p}, StrategyAsk)
	if got := result.Outcomes[0]; got != (Outcome{Patch: p, Class: ClassClean}) {
		t.Errorf("outcome = %+v", got)
	}
	want := maps.Clone(upstream)
	want["scores[7][movie]"] = val(t, "0")
	if !maps.Equal(result.Effective, want) {
		t.Errorf("effective = %v, want %v", result.Effective, want)
	}
	if len(upstream) != 2 {
		t.Error("Merge modified its input")
	}
}

// Tag patches commute and never conflict (PRF-034).
func TestTagsNeverConflict(t *testing.T) {
	for _, tag := range []string{"", "true"} {
		for _, strategy := range []Strategy{StrategyOverride, StrategyAlign, StrategyAsk} {
			for _, p := range []Patch{
				patch(t, LayerLocal, OpAdd, "tags[hdr]", "", "true"),
				patch(t, LayerLocal, OpRemove, "tags[hdr]", "true", ""),
			} {
				result := mustMerge(t, at("tags[hdr]", val(t, tag)), []Patch{p}, strategy)
				if class := result.Outcomes[0].Class; class != ClassClean && class != ClassSatisfied {
					t.Errorf("%s with upstream %q under %s: %s", p.Op, tag, strategy, class)
				}
				if result.Effective["tags[hdr]"] != p.Value {
					t.Errorf("%s with upstream %q under %s: effective %v", p.Op, tag, strategy, result.Effective)
				}
			}
		}
	}
}

// Ordered items compare as one list: reordering is a change, key order and
// whitespace are not (PRF-021, PRF-039).
func TestItemsCompareWhole(t *testing.T) {
	base := `[{"name":"A","enabled":true},{"name":"B","enabled":true}]`
	p := patch(t, LayerLocal, OpSet, "items", base, `[{"name":"A","enabled":true}]`)
	for upstream, want := range map[string]Class{
		`[ {"enabled":true,"name":"A"}, {"enabled":true,"name":"B"} ]`: ClassClean,
		`[{"name":"B","enabled":true},{"name":"A","enabled":true}]`:    ClassGuardMismatch,
	} {
		result := mustMerge(t, at("items", val(t, upstream)), []Patch{p}, StrategyAsk)
		if got := result.Outcomes[0].Class; got != want {
			t.Errorf("upstream %s: %s, want %s", upstream, got, want)
		}
	}
}

func TestLayerOrder(t *testing.T) {
	draft := patch(t, LayerDraft, OpSet, scorePath, "1", "2")
	local := patch(t, LayerLocal, OpSet, scorePath, "1", "3")
	tests := []struct {
		name, upstream, effective string
		strategy                  Strategy
	}{
		{"local wins over draft", "1", "3", StrategyOverride},
		{"aligned local falls back to the pending draft", "9", "2", StrategyAlign},
		// PRF-038 deletes a satisfied patch even when a draft sits below it.
		{"satisfied local falls back to the pending draft", "3", "2", StrategyOverride},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := at(scorePath, val(t, tt.upstream))
			result := mustMerge(t, upstream, []Patch{local, draft}, tt.strategy)
			if got := result.Effective[scorePath]; got != val(t, tt.effective) {
				t.Errorf("effective = %s, want %s", got, tt.effective)
			}
			if result.Outcomes[0].Patch.Layer != LayerDraft || result.Outcomes[1].Patch.Layer != LayerLocal {
				t.Errorf("outcomes are not in layer order: %+v", result.Outcomes)
			}
			if reversed := mustMerge(t, upstream, []Patch{draft, local}, tt.strategy); !reflect.DeepEqual(result, reversed) {
				t.Error("the result depends on the patch order")
			}
		})
	}
}

func TestPendingReclassifies(t *testing.T) {
	p := patch(t, LayerLocal, OpSet, scorePath, "-1000", "0")
	pending := mustMerge(t, at(scorePath, val(t, "-2000")), []Patch{p}, StrategyAsk).Outcomes[0].Patch

	reverted := mustMerge(t, at(scorePath, p.Base), []Patch{pending}, StrategyAsk).Outcomes[0]
	if reverted != (Outcome{Patch: p, Class: ClassClean}) {
		t.Errorf("reverted upstream: %+v", reverted)
	}
	reached := mustMerge(t, at(scorePath, p.Value), []Patch{pending}, StrategyAsk).Outcomes[0]
	if !reached.Deleted || reached.Event != EventSatisfied {
		t.Errorf("upstream reached the value: %+v", reached)
	}
	moved := mustMerge(t, at(scorePath, val(t, "-3000")), []Patch{pending}, StrategyAsk).Outcomes[0]
	if moved.Event != EventPending || moved.Patch.PendingUpstream != val(t, "-3000") || moved.Patch.Base != p.Base {
		t.Errorf("upstream moved again: %+v", moved)
	}
	// Only the user ends a pending conflict (PRF-042).
	for _, strategy := range []Strategy{StrategyOverride, StrategyAlign} {
		result := mustMerge(t, at(scorePath, val(t, "-2000")), []Patch{pending}, strategy)
		if got := result.Outcomes[0]; got.Patch != pending || got.Deleted || got.Event != EventNone {
			t.Errorf("strategy changed to %s: %+v", strategy, got)
		}
		if result.Effective[scorePath] != p.Value {
			t.Errorf("strategy changed to %s: effective %v", strategy, result.Effective)
		}
	}
}

// Merging the surviving patches again against the same upstream changes
// nothing and records no event (PRF-027).
func TestMergeIsIdempotent(t *testing.T) {
	values := []string{"", "1", "2", "3"}
	for _, strategy := range []Strategy{StrategyOverride, StrategyAlign, StrategyAsk} {
		for _, base := range values {
			for _, value := range values {
				for _, upstream := range values {
					if base == value {
						continue // PRF-035 never stores such a patch.
					}
					op := OpSet
					if value == "" {
						op = OpRemove
					}
					up := at(scorePath, val(t, upstream))
					first := mustMerge(t, up, []Patch{
						patch(t, LayerDraft, op, scorePath, base, value),
						patch(t, LayerLocal, op, scorePath, base, value),
					}, strategy)
					var kept []Patch
					for _, outcome := range first.Outcomes {
						if !outcome.Deleted {
							kept = append(kept, outcome.Patch)
						}
					}
					second := mustMerge(t, up, kept, strategy)
					if !maps.Equal(first.Effective, second.Effective) {
						t.Errorf("%s %q→%q upstream %q: effective %v then %v", strategy, base, value, upstream, first.Effective, second.Effective)
					}
					for i, outcome := range second.Outcomes {
						if outcome.Patch != kept[i] || outcome.Deleted || outcome.Event != EventNone {
							t.Errorf("%s %q→%q upstream %q: second merge %+v", strategy, base, value, upstream, outcome)
						}
					}
				}
			}
		}
	}
}

func TestResolve(t *testing.T) {
	active := patch(t, LayerLocal, OpSet, scorePath, "1", "2")
	pending := active
	pending.State, pending.Conflict, pending.PendingUpstream = StatePending, ClassGuardMismatch, val(t, "3")
	rebased := active
	rebased.Base = val(t, "4")
	tests := []struct {
		name, upstream string
		resolution     Resolution
		want           Outcome
	}{
		{"keep uses the current upstream", "4", ResolutionKeep, Outcome{Patch: rebased, Class: ClassGuardMismatch}},
		{"keep after a revert", "1", ResolutionKeep, Outcome{Patch: active, Class: ClassClean}},
		{"keep when satisfied", "2", ResolutionKeep, Outcome{Patch: pending, Class: ClassSatisfied, Deleted: true}},
		{"keep a missing target", "", ResolutionKeep, Outcome{Patch: active, Class: ClassMissingTarget, NeedsDetach: true}},
		{"take", "4", ResolutionTake, Outcome{Patch: pending, Class: ClassGuardMismatch, Deleted: true}},
		{"take after a revert", "1", ResolutionTake, Outcome{Patch: pending, Class: ClassClean, Deleted: true}},
		{"take a missing target", "", ResolutionTake, Outcome{Patch: pending, Class: ClassMissingTarget, Deleted: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.want.Event = EventResolved
			got, err := Resolve(pending, val(t, tt.upstream), tt.resolution)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
	if _, err := Resolve(active, val(t, "3"), ResolutionKeep); !errors.Is(err, ErrInvalidPatch) {
		t.Errorf("active patch: %v", err)
	}
	if _, err := Resolve(pending, val(t, "3"), "other"); !errors.Is(err, ErrInvalidPatch) {
		t.Errorf("unknown resolution: %v", err)
	}
}

func TestMergeRejectsInvalidInput(t *testing.T) {
	good := patch(t, LayerLocal, OpSet, scorePath, "1", "2")
	mutate := func(change func(*Patch)) []Patch {
		p := good
		change(&p)
		return []Patch{p}
	}
	for name, patches := range map[string][]Patch{
		"duplicate path": {good, good},
		"empty path":     mutate(func(p *Patch) { p.Path = "" }),
		"unknown layer":  mutate(func(p *Patch) { p.Layer = "upstream" }),
		"unknown state":  mutate(func(p *Patch) { p.State = "" }),
		"entity create":  mutate(func(p *Patch) { p.Op = "create" }),
		"entity delete":  mutate(func(p *Patch) { p.Op = "delete" }),
		"set no value":   mutate(func(p *Patch) { p.Value = Absent }),
		"remove a value": mutate(func(p *Patch) { p.Op = OpRemove }),
	} {
		if _, err := Merge(nil, patches, StrategyAsk); !errors.Is(err, ErrInvalidPatch) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Merge(nil, nil, "newest"); !errors.Is(err, ErrInvalidPatch) {
		t.Errorf("unknown strategy: %v", err)
	}
}

func TestParseValue(t *testing.T) {
	if a, b := val(t, `{"b":[1,2],"a":null}`), val(t, ` { "a" : null, "b" : [1, 2] } `); a != b {
		t.Errorf("%s != %s", a, b)
	}
	if null := val(t, "null"); null == Absent || null.IsAbsent() || string(null.JSON()) != "null" {
		t.Errorf("null = %q", null.JSON())
	}
	if val(t, "9007199254740993") == val(t, "9007199254740992") {
		t.Error("large integers lost precision")
	}
	if Absent.JSON() != nil {
		t.Error("absent has JSON")
	}
	encoded, err := ValueOf(map[string]int{"b": 2, "a": 1})
	if err != nil || encoded != val(t, `{"a":1,"b":2}`) {
		t.Errorf("ValueOf = %s, %v", encoded, err)
	}
	for _, raw := range []string{"", "{", "1 2", "1 }"} {
		if _, err := ParseValue([]byte(raw)); err == nil {
			t.Errorf("ParseValue(%q) succeeded", raw)
		}
	}
}

func TestMergeKeepsPublishedDraftUntilSatisfied(t *testing.T) {
	p := patch(t, LayerDraft, OpSet, scorePath, "1", "2")
	p.State = StatePublished
	clean := mustMerge(t, at(scorePath, val(t, "1")), []Patch{p}, StrategyOverride)
	if clean.Outcomes[0] != (Outcome{Patch: p, Class: ClassClean}) {
		t.Errorf("before the pull: %+v", clean.Outcomes[0])
	}
	done := mustMerge(t, at(scorePath, val(t, "2")), []Patch{p}, StrategyOverride)
	if !slices.ContainsFunc(done.Outcomes, func(o Outcome) bool { return o.Deleted && o.Event == EventSatisfied }) {
		t.Errorf("after the pull: %+v", done.Outcomes)
	}
}
