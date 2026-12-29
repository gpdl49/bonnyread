package seeding

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func f64(v float64) *float64 { return &v }
func i64(v int64) *int64     { return &v }

func TestSelectFirstMatchingRuleByPriority(t *testing.T) {
	private := true
	rules := []Rule{
		{ID: "off", Enabled: false, Priority: 0},
		{ID: "public", Enabled: true, Priority: 1, Scope: Scope{Privacy: PrivacyPublic}},
		{ID: "tv-private", Enabled: true, Priority: 2, Scope: Scope{Privacy: PrivacyPrivate, MediaKinds: []string{"tv"}}},
		{ID: "indexer", Enabled: true, Priority: 3, Scope: Scope{IndexerIDs: []string{"a"}, Phases: []string{"imported"}}},
	}
	fallback := Default(ActionRemove)
	for _, tc := range []struct {
		subject Subject
		want    string
	}{
		{Subject{Private: &private, MediaKind: "tv"}, "tv-private"},
		{Subject{Private: &private, MediaKind: "movie", IndexerID: "a", Phase: "imported"}, "indexer"},
		{Subject{Private: &private, MediaKind: "movie", IndexerID: "a", Phase: "failed"}, "default"},
		{Subject{MediaKind: "tv"}, "default"}, // unknown privacy matches neither privacy scope
	} {
		if got := Select(rules, tc.subject, fallback); got.ID != tc.want {
			t.Errorf("%+v: rule %s, want %s", tc.subject, got.ID, tc.want)
		}
	}
}

func TestEvaluateRules(t *testing.T) {
	obligation := model.SeedObligation{Mode: model.SeedRatioOrTime, MinRatio: 1, MinSeconds: 3600}
	for _, tc := range []struct {
		name  string
		rule  Rule
		state State
		want  Verdict
	}{
		{"default acts once the obligation is met", Default(ActionRemoveData), State{Obligation: obligation, Ratio: 1},
			Verdict{true, ActionRemoveData, ReasonRatio}},
		{"default waits for the obligation", Default(ActionRemove), State{Obligation: obligation, Ratio: 0.5}, Verdict{}},
		{"ratio goal waits for min seed time", Rule{MaxRatio: f64(2), MinSeedSeconds: 7200, Action: ActionStop},
			State{Obligation: obligation, Ratio: 3, SeedingSeconds: 3600}, Verdict{}},
		{"seed time goal", Rule{MaxSeedSeconds: i64(7200), Action: ActionStop},
			State{Obligation: obligation, Ratio: 3, SeedingSeconds: 7200}, Verdict{true, ActionStop, ReasonSeedTime}},
		{"inactive goal", Rule{MaxInactiveSeconds: i64(600), Action: ActionRemove},
			State{Obligation: obligation, Ratio: 1, InactiveSeconds: 900}, Verdict{true, ActionRemove, ReasonInactive}},
		{"unknown inactivity never fires", Rule{MaxInactiveSeconds: i64(600), Action: ActionRemove},
			State{Obligation: obligation, Ratio: 1, InactiveSeconds: -1}, Verdict{}},
		{"min seeders guard", Rule{MaxRatio: f64(0), MinSeeders: i64(3), Action: ActionRemove},
			State{Obligation: obligation, Ratio: 1, Seeders: 2}, Verdict{}},
		{"public unlinked remove_now skips the obligation", Rule{WhenUnlinked: WhenUnlinkedRemoveNow, Action: ActionRemoveData},
			State{Obligation: obligation, Unlinked: true}, Verdict{true, ActionRemoveData, ReasonUnlinked}},
		{"private unlinked waits for the obligation", Rule{WhenUnlinked: WhenUnlinkedRemoveNow, Action: ActionRemoveData},
			State{Obligation: obligation, Unlinked: true, Private: true}, Verdict{}},
		{"unlinked after obligation", Rule{WhenUnlinked: WhenUnlinkedRemoveAfterObligation, Action: ActionRemove},
			State{Obligation: obligation, Unlinked: true, Private: true, SeedingSeconds: 3600}, Verdict{true, ActionRemove, ReasonUnlinked}},
		{"keep never removes for unlinked", Rule{WhenUnlinked: WhenUnlinkedKeep, Action: ActionRemove},
			State{Obligation: obligation, Unlinked: true, Ratio: 5}, Verdict{}},
		{"unregistered voids the obligation, linked keeps data", Rule{Action: ActionRemoveData, UnregisteredAfter: 60},
			State{Obligation: obligation, Private: true, UnregisteredSeconds: 60}, Verdict{true, ActionRemove, ReasonUnregistered}},
		{"unregistered and unlinked removes data", Default(ActionRemoveData),
			State{Obligation: obligation, Private: true, UnregisteredSeconds: 3600, Unlinked: true}, Verdict{true, ActionRemoveData, ReasonUnregistered}},
	} {
		if got := Evaluate(tc.rule, tc.state); got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
	}
}
