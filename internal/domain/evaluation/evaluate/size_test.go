package evaluate

import (
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

func TestMovieSizeGateBoundaries(t *testing.T) {
	const id = "WEBDL-1080p"
	profile, _, err := Compile(arr.Engine{}, Profile{Name: "Synthetic", Items: []Item{{Name: id, Qualities: []string{id}, Allowed: true}}, Cutoff: id, UpgradeScoreIncrement: 1}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	maximum := 10.5
	target := Target{MovieTitle: "Lantern Harbor", MovieYear: 2024, RuntimeMinutes: 100, Monitored: true,
		SizeDefinitions: map[string]SizeDefinition{id: {Min: 2.5, Preferred: 8, Max: &maximum}}}
	release := Release{ID: "synthetic", Title: "Lantern.Harbor.2024.1080p.WEB-DL.H264-Size", Protocol: "usenet"}
	for _, tc := range []struct {
		name    string
		size    int64
		runtime int
		code    Code
		outcome Outcome
		verdict Verdict
	}{
		{"minimum", 250 * sizeUnit, 100, SizeOutOfRange, Pass, Accept},
		{"below minimum", 250*sizeUnit - 1, 100, SizeOutOfRange, Fail, Reject},
		{"maximum", 1050 * sizeUnit, 100, SizeOutOfRange, Pass, Accept},
		{"above maximum", 1050*sizeUnit + 1, 100, SizeOutOfRange, Fail, Reject},
		{"unknown size", 0, 100, SizeUnknown, UnknownState, Accept},
		{"unknown runtime", 250 * sizeUnit, 0, UnknownRuntime, Fail, Reject},
		{"unknown size and runtime", 0, 0, SizeUnknown, UnknownState, Accept},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release.Size = tc.size
			target.RuntimeMinutes = tc.runtime
			got := profile.Evaluate(t.Context(), release, target, Options{Mode: Interactive, Explain: true})
			if got.Verdict != tc.verdict || !slices.ContainsFunc(got.Findings, func(f Finding) bool {
				return f.Code == tc.code && f.Outcome == tc.outcome
			}) {
				t.Fatalf("got %s with findings %+v, want %s and %s/%s", got.Verdict, got.Findings, tc.verdict, tc.code, tc.outcome)
			}
		})
	}

	target.RuntimeMinutes = 100
	release.Size = 800 * sizeUnit
	closest := profile.Evaluate(t.Context(), release, target, Options{Mode: Interactive}).Key
	release.Size = 1050 * sizeUnit
	farther := profile.Evaluate(t.Context(), release, target, Options{Mode: Interactive}).Key
	if comparison, key := rank.Compare(closest, farther, rank.MovieKeys); comparison <= 0 || key != rank.Size {
		t.Fatalf("preferred size did not win: %d, %s", comparison, key)
	}
}
