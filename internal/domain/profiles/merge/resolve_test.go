package merge

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
)

func TestResolveConflictsPreservesLayerPrecedence(t *testing.T) {
	draft := patch(t, LayerDraft, OpSet, scorePath, "1", "2")
	local := patch(t, LayerLocal, OpSet, scorePath, "1", "3")
	other := patch(t, LayerLocal, OpSet, "min_cf_score", "1", "5")
	seen := map[string]Value{scorePath: val(t, "7"), other.Path: val(t, "6")}
	pending := mustMerge(t, seen, []Patch{draft, local, other}, StrategyAsk).Outcomes
	patches := []Patch{pending[2].Patch, pending[1].Patch, pending[0].Patch}
	current := maps.Clone(seen)
	current[scorePath] = val(t, "8")
	draftKeep := ResolutionRequest{LayerDraft, scorePath, ResolutionKeep}
	draftTake := ResolutionRequest{LayerDraft, scorePath, ResolutionTake}
	localTake := ResolutionRequest{LayerLocal, scorePath, ResolutionTake}
	draft.Base = current[scorePath]

	for _, tt := range []struct {
		name       string
		requests   []ResolutionRequest
		effective  Value
		draftEvent Event
		localEvent Event
	}{
		{"keeping draft leaves pending local effective", []ResolutionRequest{draftKeep}, local.Value, EventResolved, EventPending},
		{"taking draft leaves pending local effective", []ResolutionRequest{draftTake}, local.Value, EventResolved, EventPending},
		{"taking local reveals pending draft", []ResolutionRequest{localTake}, draft.Value, EventPending, EventResolved},
		{"taking local reveals kept draft", []ResolutionRequest{localTake, draftKeep}, draft.Value, EventResolved, EventResolved},
		{"taking both reveals upstream", []ResolutionRequest{localTake, draftTake}, current[scorePath], EventResolved, EventResolved},
	} {
		t.Run(tt.name, func(t *testing.T) {
			original := slices.Clone(patches)
			requests := slices.Clone(tt.requests)
			result, err := ResolveConflicts(current, patches, StrategyAlign, requests)
			if err != nil {
				t.Fatal(err)
			}
			if want := (map[string]Value{scorePath: tt.effective, other.Path: other.Value}); !maps.Equal(result.Effective, want) {
				t.Errorf("effective = %v, want %v", result.Effective, want)
			}
			if result.Outcomes[0] != (Outcome{Patch: pending[0].Patch, Class: ClassGuardMismatch}) {
				t.Errorf("unselected conflict changed: %+v", result.Outcomes[0])
			}
			for i, wantEvent := range []Event{tt.draftEvent, tt.localEvent} {
				got := result.Outcomes[i+1]
				want := Outcome{Patch: pending[i+1].Patch, Class: ClassGuardMismatch, Event: wantEvent}
				if wantEvent == EventPending {
					want.Patch.PendingUpstream = current[scorePath]
				} else if slices.Contains(requests, draftKeep) && i == 0 {
					want.Patch = draft
				} else {
					want.Deleted = true
				}
				if got != want {
					t.Errorf("outcome %d = %+v, want %+v", i, got, want)
				}
			}
			if !slices.Equal(patches, original) || !slices.Equal(requests, tt.requests) || current[scorePath] != val(t, "8") {
				t.Fatal("resolution changed its inputs")
			}
			slices.Reverse(original)
			slices.Reverse(requests)
			reordered, err := ResolveConflicts(current, original, StrategyAlign, requests)
			if err != nil || !reflect.DeepEqual(result, reordered) {
				t.Errorf("the result depends on input order: %+v, %v", reordered, err)
			}
		})
	}
}

func TestResolveConflictsStaleBatch(t *testing.T) {
	local := patch(t, LayerLocal, OpSet, scorePath, "1", "2")
	other := patch(t, LayerDraft, OpSet, "min_cf_score", "3", "4")
	up := map[string]Value{scorePath: val(t, "5"), other.Path: val(t, "6")}
	initial := mustMerge(t, up, []Patch{other, local}, StrategyAsk)
	requests := []ResolutionRequest{{other.Layer, other.Path, ResolutionKeep}, {local.Layer, local.Path, ResolutionTake}}
	for _, tt := range []struct {
		name     string
		upstream Value
	}{
		{"upstream reached base and conflict became active", local.Base},
		{"upstream reached value and patch was deleted", local.Value},
	} {
		t.Run(tt.name, func(t *testing.T) {
			current := maps.Clone(up)
			current[scorePath] = tt.upstream
			remerged := mustMerge(t, current, []Patch{initial.Outcomes[0].Patch, initial.Outcomes[1].Patch}, StrategyAsk)
			stored := []Patch{remerged.Outcomes[0].Patch}
			if !remerged.Outcomes[1].Deleted {
				stored = append(stored, remerged.Outcomes[1].Patch)
			}
			original := slices.Clone(stored)
			got, err := ResolveConflicts(current, stored, StrategyAsk, requests)
			if !errors.Is(err, ErrStaleConflict) || !reflect.DeepEqual(got, Result{}) {
				t.Errorf("stale batch = %+v, %v", got, err)
			}
			if !slices.Equal(stored, original) {
				t.Error("a stale batch changed stored patches")
			}
		})
	}
}

func TestResolveConflictsMissingMember(t *testing.T) {
	p := patch(t, LayerLocal, OpSet, scorePath, "1", "2")
	pending := mustMerge(t, nil, []Patch{p}, StrategyAsk).Outcomes[0].Patch
	for _, resolution := range []Resolution{ResolutionKeep, ResolutionTake} {
		got, err := ResolveConflicts(nil, []Patch{pending}, StrategyAsk, []ResolutionRequest{{p.Layer, p.Path, resolution}})
		if err != nil {
			t.Fatal(err)
		}
		outcome := Outcome{Patch: pending, Class: ClassMissingTarget, Event: EventResolved, Deleted: true}
		effective := Absent
		if resolution == ResolutionKeep {
			outcome.Patch, outcome.Deleted, outcome.NeedsDetach = p, false, true
			effective = p.Value
		}
		if got.Outcomes[0] != outcome || !maps.Equal(got.Effective, at(p.Path, effective)) {
			t.Errorf("%s = %+v, want %+v with effective %v", resolution, got, outcome, effective)
		}
	}
}

func TestResolveConflictsRejectsInvalidBatch(t *testing.T) {
	p := patch(t, LayerLocal, OpSet, scorePath, "1", "2")
	up := at(p.Path, val(t, "3"))
	merged := mustMerge(t, up, []Patch{p}, StrategyAsk)
	stored := []Patch{merged.Outcomes[0].Patch}
	valid := ResolutionRequest{p.Layer, p.Path, ResolutionKeep}
	for name, requests := range map[string][]ResolutionRequest{
		"duplicate":      {valid, valid},
		"unknown action": {{p.Layer, p.Path, "skip"}},
		"unknown layer":  {{"upstream", p.Path, ResolutionKeep}},
		"empty path":     {{p.Layer, "", ResolutionTake}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ResolveConflicts(up, stored, StrategyAsk, requests)
			if !errors.Is(err, ErrInvalidPatch) || !reflect.DeepEqual(got, Result{}) {
				t.Errorf("invalid batch = %+v, %v", got, err)
			}
		})
	}
	got, err := ResolveConflicts(up, []Patch{p}, StrategyAsk, nil)
	if err != nil || !reflect.DeepEqual(got, merged) {
		t.Errorf("empty batch = %+v, %v", got, err)
	}
}
