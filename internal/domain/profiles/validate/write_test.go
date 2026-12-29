package validate

import (
	"errors"
	"reflect"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
)

func TestCheckEditMatchesMergeEdit(t *testing.T) {
	db := testDB(t)
	upstream := doc(t, goodProfile)
	candidate := doc(t, with(goodProfile, map[string]string{"scores[5][*]": `25`, "min_cf_score": `50`}))
	got, err := CheckEdit(db, idProfile, merge.AggregateQualityProfile, merge.LayerLocal, merge.StrategyOverride, upstream, nil, candidate)
	if err != nil {
		t.Fatal(err)
	}
	want, err := merge.Edit(merge.AggregateQualityProfile, merge.LayerLocal, upstream, nil, candidate)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) || len(got.Patches) != 2 {
		t.Fatalf("CheckEdit = %+v, want %+v", got, want)
	}
}

func TestCheckEditRejectsInvalidCandidate(t *testing.T) {
	db := testDB(t)
	upstream := doc(t, goodProfile)
	for name, changes := range map[string]map[string]string{
		"missing custom format": {"scores[42][*]": `1`},
		"second cutoff":         {"items": `[{"quality":"A","enabled":true,"cutoff":true},{"quality":"B","enabled":true,"cutoff":true}]`},
		"zero increment":        {"upgrade_score_increment": `0`},
		"name collision":        {"name": `"crit"`},
	} {
		t.Run(name, func(t *testing.T) {
			db := db
			if name == "name collision" {
				// A profile may not take another profile's name; a custom
				// format's name is free, so add a colliding profile.
				var err error
				db, err = NewDatabase([]Entity{
					{ID: idProfile, Kind: merge.AggregateQualityProfile, Name: "WEB-1080p"},
					{ID: 9, Kind: merge.AggregateQualityProfile, Name: "CRIT"},
					{ID: idCF, Kind: merge.AggregateCustomFormat, Name: "HDR Formats"},
					{ID: idOtherCF, Kind: merge.AggregateCustomFormat, Name: "CRIT"},
					{ID: idDelay, Kind: merge.AggregateDelayProfile, Name: "Default"},
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			result, err := CheckEdit(db, idProfile, merge.AggregateQualityProfile, merge.LayerLocal, merge.StrategyOverride,
				upstream, nil, doc(t, with(goodProfile, changes)))
			if !errors.Is(err, ErrInvalidAggregate) {
				t.Fatalf("err = %v, want ErrInvalidAggregate", err)
			}
			if !reflect.DeepEqual(result, merge.EditResult{}) {
				t.Fatalf("result = %+v, want zero", result)
			}
		})
	}
}

func TestCheckEditRejectsRegexWrite(t *testing.T) {
	db := testDB(t)
	upstream := doc(t, map[string]string{"name": `"HDR"`, "pattern": `"HDR"`})
	_, err := CheckEdit(db, idRegex, merge.AggregateRegex, merge.LayerLocal, merge.StrategyAsk,
		upstream, nil, doc(t, map[string]string{"name": `"HDR"`, "pattern": `"HDR("`}))
	var verr *Error
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v", err)
	}
	expect(t, verr.Problems, "pattern_compile@pattern")
}

// A path error from merge.Edit is returned as is, not as a validation error.
func TestCheckEditPassesThroughPathErrors(t *testing.T) {
	_, err := CheckEdit(testDB(t), idRegex, merge.AggregateRegex, merge.LayerLocal, merge.StrategyAsk,
		doc(t, map[string]string{"name": `"HDR"`, "pattern": `"x"`}), nil,
		doc(t, map[string]string{"name": `"HDR"`, "pattern": `"x"`, "items": `[]`}))
	if !errors.Is(err, merge.ErrInvalidPatch) || errors.Is(err, ErrInvalidAggregate) {
		t.Fatalf("err = %v, want ErrInvalidPatch", err)
	}
}

// Editing an entity whose upstream content already breaks a rule succeeds
// when the edit does not add a problem (PRF-025).
func TestCheckEditToleratesUpstreamProblems(t *testing.T) {
	db := testDB(t)
	broken := with(goodProfile, map[string]string{"upgrade_score_increment": `0`})
	_, err := CheckEdit(db, idProfile, merge.AggregateQualityProfile, merge.LayerLocal, merge.StrategyOverride,
		doc(t, broken), nil, doc(t, with(broken, map[string]string{"min_cf_score": `5`})))
	if err != nil {
		t.Fatal(err)
	}
}

// Setting a local patch back to its base deletes it, so a draft below it
// shows through (merge.Edit Shadowed). The stored effective state is what
// readers see, so an invalid shadowed draft rejects the write even though
// the candidate is valid.
func TestCheckEditValidatesShadowedEffectiveState(t *testing.T) {
	db := testDB(t)
	upstream := doc(t, goodProfile)
	twoCutoffs := `[{"quality":"A","enabled":true,"cutoff":true},{"quality":"B","enabled":true,"cutoff":true}]`
	oneCutoff := `[{"quality":"A","enabled":true,"cutoff":true}]`
	patches := []merge.Patch{
		{Layer: merge.LayerDraft, Op: merge.OpSet, Path: "items", Base: val(t, goodItems), Value: val(t, twoCutoffs), State: merge.StateActive},
		{Layer: merge.LayerLocal, Op: merge.OpSet, Path: "items", Base: val(t, goodItems), Value: val(t, oneCutoff), State: merge.StateActive},
	}
	result, err := merge.Edit(merge.AggregateQualityProfile, merge.LayerLocal, upstream, patches, upstream)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Shadowed) != 1 || result.Shadowed[0] != "items" {
		t.Fatalf("fixture does not shadow items: %+v", result)
	}
	_, err = CheckEdit(db, idProfile, merge.AggregateQualityProfile, merge.LayerLocal, merge.StrategyAsk, upstream, patches, upstream)
	var verr *Error
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v, want *Error", err)
	}
	expect(t, verr.Problems, "cutoff@items")
}

// delayConflict is a delay profile whose local patches switch to only_usenet
// and remove the torrent delay, while upstream changed the torrent delay, so
// the removal is pending under ask.
func delayConflict(t *testing.T) (map[string]merge.Value, []merge.Patch) {
	upstream := doc(t, with(goodDelay, map[string]string{"torrent_delay": `120`}))
	patches := []merge.Patch{
		{Layer: merge.LayerLocal, Op: merge.OpSet, Path: "protocol", Base: val(t, `{"preferred_protocol":"prefer_usenet"}`),
			Value: val(t, `{"preferred_protocol":"only_usenet"}`), State: merge.StateActive},
		{Layer: merge.LayerLocal, Op: merge.OpRemove, Path: "torrent_delay", Base: val(t, `60`),
			State: merge.StatePending, Conflict: merge.ClassGuardMismatch, PendingUpstream: val(t, `120`)},
	}
	return upstream, patches
}

func TestCheckResolutionRejectsInvalidTake(t *testing.T) {
	db := testDB(t)
	upstream, patches := delayConflict(t)
	current, err := merge.Merge(upstream, patches, merge.StrategyAsk)
	if err != nil {
		t.Fatal(err)
	}
	expect(t, Validate(db, idDelay, merge.AggregateDelayProfile, current.Effective))

	take := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "torrent_delay", Resolution: merge.ResolutionTake}}
	result, err := CheckResolution(db, idDelay, merge.AggregateDelayProfile, upstream, patches, merge.StrategyAsk, take)
	var verr *Error
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v, want *Error", err)
	}
	expect(t, verr.Problems, "delay_protocol@protocol")
	if result.Effective != nil || result.Outcomes != nil {
		t.Fatalf("result = %+v, want zero", result)
	}
}

func TestCheckResolutionAcceptsValidKeep(t *testing.T) {
	db := testDB(t)
	upstream, patches := delayConflict(t)
	keep := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "torrent_delay", Resolution: merge.ResolutionKeep}}
	got, err := CheckResolution(db, idDelay, merge.AggregateDelayProfile, upstream, patches, merge.StrategyAsk, keep)
	if err != nil {
		t.Fatal(err)
	}
	want, err := merge.ResolveConflicts(upstream, patches, merge.StrategyAsk, keep)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("CheckResolution = %+v, want %+v", got, want)
	}
	if _, present := got.Effective["torrent_delay"]; present {
		t.Fatal("keep left torrent_delay present")
	}
}

func TestCheckResolutionPassesThroughStaleConflicts(t *testing.T) {
	upstream, patches := delayConflict(t)
	stale := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "protocol", Resolution: merge.ResolutionTake}}
	_, err := CheckResolution(testDB(t), idDelay, merge.AggregateDelayProfile, upstream, patches, merge.StrategyAsk, stale)
	if !errors.Is(err, merge.ErrStaleConflict) {
		t.Fatalf("err = %v, want ErrStaleConflict", err)
	}
}
