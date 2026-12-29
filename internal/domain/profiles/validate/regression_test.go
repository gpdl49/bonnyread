package validate

import (
	"errors"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
)

// Regressions for replacing an invalid value with another invalid value at
// the same path: the problem keeps its code and path but is new.

func mustReject(t *testing.T, err error, want ...string) *Error {
	t.Helper()
	var verr *Error
	if !errors.As(err, &verr) || !errors.Is(err, ErrInvalidAggregate) {
		t.Fatalf("err = %v, want *Error", err)
	}
	expect(t, verr.Problems, want...)
	return verr
}

func TestCheckWriteSamePathReplacement(t *testing.T) {
	db := testDB(t)
	badRegex := map[string]string{"name": `"HDR"`, "description": `"x"`, "pattern": `"HDR("`}
	current := doc(t, badRegex)
	if err := CheckWrite(db, idRegex, merge.AggregateRegex, current, doc(t, with(badRegex, map[string]string{"description": `"y"`}))); err != nil {
		t.Fatalf("unrelated edit rejected: %v", err)
	}
	mustReject(t, CheckWrite(db, idRegex, merge.AggregateRegex, current, doc(t, with(badRegex, map[string]string{"pattern": `"[unclosed"`}))),
		"pattern_compile@pattern")

	twoCutoffs := with(goodProfile, map[string]string{"items": `[{"quality":"A","enabled":true,"cutoff":true},{"quality":"B","enabled":true,"cutoff":true}]`})
	mustReject(t, CheckWrite(db, idProfile, merge.AggregateQualityProfile, doc(t, twoCutoffs),
		doc(t, with(twoCutoffs, map[string]string{"items": `[{"quality":"C","enabled":true,"cutoff":true},{"quality":"D","enabled":true,"cutoff":true}]`}))),
		"cutoff@items")
}

// A cross-path rule is new when any path that decides it changes.
func TestCheckWriteCrossPathReplacement(t *testing.T) {
	db := testDB(t)
	unpaired := with(goodDelay, map[string]string{"torrent_delay": ""})
	current := doc(t, unpaired)
	if err := CheckWrite(db, idDelay, merge.AggregateDelayProfile, current, doc(t, with(unpaired, map[string]string{"name": `"Renamed"`}))); err != nil {
		t.Fatalf("unrelated edit rejected: %v", err)
	}
	mustReject(t, CheckWrite(db, idDelay, merge.AggregateDelayProfile, current, doc(t, with(unpaired, map[string]string{"usenet_delay": `30`}))),
		"delay_protocol@protocol")
	mustReject(t, CheckWrite(db, idDelay, merge.AggregateDelayProfile, current,
		doc(t, with(unpaired, map[string]string{"protocol": `{"preferred_protocol":"prefer_torrent"}`}))),
		"delay_protocol@protocol")
}

func TestCheckEditSamePathReplacement(t *testing.T) {
	db := testDB(t)
	broken := with(goodProfile, map[string]string{"upgrade_score_increment": `0`})
	_, err := CheckEdit(db, idProfile, merge.AggregateQualityProfile, merge.LayerLocal, merge.StrategyOverride,
		doc(t, broken), nil, doc(t, with(broken, map[string]string{"upgrade_score_increment": `-3`})))
	mustReject(t, err, "upgrade_score_increment@upgrade_score_increment")

	badRegex := map[string]string{"name": `"HDR"`, "pattern": `"HDR("`}
	_, err = CheckEdit(db, idRegex, merge.AggregateRegex, merge.LayerLocal, merge.StrategyAsk,
		doc(t, badRegex), nil, doc(t, with(badRegex, map[string]string{"pattern": `"(?<x"`})))
	mustReject(t, err, "pattern_compile@pattern")
}

// regexConflict has an invalid upstream pattern and a pending local patch
// holding a different invalid pattern.
func regexConflict(t *testing.T) (map[string]merge.Value, []merge.Patch) {
	upstream := doc(t, map[string]string{"name": `"HDR"`, "pattern": `"A("`})
	patches := []merge.Patch{{Layer: merge.LayerLocal, Op: merge.OpSet, Path: "pattern", Base: val(t, `"C"`), Value: val(t, `"B("`),
		State: merge.StatePending, Conflict: merge.ClassGuardMismatch, PendingUpstream: val(t, `"A("`)}}
	return upstream, patches
}

func TestCheckResolutionSamePathReplacement(t *testing.T) {
	db := testDB(t)
	upstream, patches := regexConflict(t)
	take := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "pattern", Resolution: merge.ResolutionTake}}
	_, err := CheckResolution(db, idRegex, merge.AggregateRegex, upstream, patches, merge.StrategyAsk, take)
	mustReject(t, err, "pattern_compile@pattern")
	// Keep leaves the same invalid value in effect: nothing is introduced.
	keep := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "pattern", Resolution: merge.ResolutionKeep}}
	if _, err := CheckResolution(db, idRegex, merge.AggregateRegex, upstream, patches, merge.StrategyAsk, keep); err != nil {
		t.Fatalf("keep rejected: %v", err)
	}
}

func TestCheckResolutionPreservesUnrelatedUpstreamProblem(t *testing.T) {
	db := testDB(t)
	upstream := doc(t, with(goodProfile, map[string]string{"upgrade_score_increment": `0`, "min_cf_score": `20`}))
	patches := []merge.Patch{{Layer: merge.LayerLocal, Op: merge.OpSet, Path: "min_cf_score", Base: val(t, `0`), Value: val(t, `10`),
		State: merge.StatePending, Conflict: merge.ClassGuardMismatch, PendingUpstream: val(t, `20`)}}
	for _, resolution := range []merge.Resolution{merge.ResolutionTake, merge.ResolutionKeep} {
		requests := []merge.ResolutionRequest{{Layer: merge.LayerLocal, Path: "min_cf_score", Resolution: resolution}}
		if _, err := CheckResolution(db, idProfile, merge.AggregateQualityProfile, upstream, patches, merge.StrategyAsk, requests); err != nil {
			t.Fatalf("%s rejected: %v", resolution, err)
		}
	}
}

func TestProblemsDoNotExposeValues(t *testing.T) {
	db, err := NewDatabase([]Entity{
		{ID: 1, Kind: merge.AggregateRegex, Name: "SecretName"},
		{ID: 2, Kind: merge.AggregateQualityProfile, Name: "SecretProfile"},
	})
	if err != nil {
		t.Fatal(err)
	}
	secrets := []string{"secretname", "SecretPattern", "SecretQuality", "SecretGroup", "secret_protocol", "secret_domain"}
	var all []Problem
	all = append(all, Validate(db, 0, merge.AggregateRegex, doc(t, map[string]string{"name": `"secretname"`, "pattern": `"SecretPattern("`}))...)
	all = append(all, Validate(db, 0, merge.AggregateRegex, doc(t, map[string]string{"name": `"x"`, "pattern": `"\\p{IsSecretPattern}"`}))...)
	all = append(all, Validate(db, 0, merge.AggregateQualityProfile, doc(t, map[string]string{"name": `"p"`, "upgrade_score_increment": `1`,
		"items": `[{"quality":"SecretQuality","enabled":true,"cutoff":true},{"quality":"SecretQuality"},` +
			`{"group":{"name":"SecretGroup","members":[]}},{"group":{"name":"SecretGroup","members":["Q"]}}]`}))...)
	all = append(all, Validate(db, 0, merge.AggregateDelayProfile, doc(t, map[string]string{"name": `"d"`, "protocol": `{"preferred_protocol":"secret_protocol"}`}))...)
	all = append(all, Validate(db, 0, merge.AggregateCustomFormat, doc(t, map[string]string{"name": `"c"`, "conditions[x]": `{"domain":"secret_domain"}`}))...)
	if len(all) < 6 {
		t.Fatalf("fixture produced too few problems: %v", all)
	}
	text := (&Error{Problems: all}).Error()
	for _, secret := range secrets {
		if strings.Contains(strings.ToLower(text), strings.ToLower(secret)) {
			t.Errorf("problem text exposes %q: %s", secret, text)
		}
	}
}
