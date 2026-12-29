package evaluate

import (
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr/movie"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
)

// fixtureProfile mirrors the profile the quality_profiles migration seeds:
// every movie quality listed, only WEBDL-1080p allowed, H.264 scored +10.
func fixtureProfile(t *testing.T) *Compiled {
	t.Helper()
	var items []Item
	for _, q := range quality.Movie() {
		items = append(items, single(q.ID, q.ID == "WEBDL-1080p"))
	}
	p := Profile{Name: "Bonnyread fixture 1080p", Items: items, Cutoff: "WEBDL-1080p", UpgradeScoreIncrement: 1,
		Scores: map[string]int{"H.264": 10}}
	c, problems, err := Compile(arr.Engine{}, p, []customformat.Format{{Name: "H.264",
		Conditions: []cond.Condition{{Name: "H.264", Type: cond.Codec, Values: []string{"h264"}}}}}, nil)
	if err != nil || len(problems) > 0 {
		t.Fatal(err, problems)
	}
	return c
}

// TestFixtureProfileEquivalence keeps the verdicts of the fixed first-live
// check that the seeded default profile replaces; the reason codes are now
// the EVL-111 codes.
func TestFixtureProfileEquivalence(t *testing.T) {
	c := fixtureProfile(t)
	tests := []struct {
		name, release string
		want          Code // "" accepts
	}{
		{"fixture accepted", fixture.AcceptedTitle, ""},
		{"fixture rejected", fixture.RejectedTitle, QualityNotAllowed},
		{"wrong year", "Lantern.Harbor.2021.1080p.WEB-DL.x264-BONNY", SearchMismatch},
		{"target in group", "Another.Movie.2024.1080p.WEB-DL.x264-Lantern.Harbor", SearchMismatch},
		{"target only as subgroup", "[Lantern Harbor] Another.Movie.2024.1080p.WEB-DL.x264", SearchMismatch},
		{"year in suffix", "Lantern.Harbor.1080p.WEB-DL.x264-Lantern.Harbor.2024", Unparseable},
		{"sample", "Lantern.Harbor.2024.Sample.1080p.WEB-DL.x264-BONNY.mkv", Sample},
		{"sample after group", "Lantern.Harbor.2024.1080p.WEB-DL.x264-BONNY-sample.mkv", Sample},
		{"trailer", "Lantern Harbor (2024) [Trailer] 1080p WEB-DL x264-BONNY", Sample},
		{"trailer before title", "[Trailer] Lantern Harbor (2024) 1080p WEB-DL x264-BONNY", Sample},
		{"hash", "b7e2c94f1a0d38e65c7f2a9e4d1b80c3.nzb", Obfuscated},
		{"obfuscated", "Lantern.Harbor.2024.1080p.WEB-DL.x264-BONNY-Obfuscated", Obfuscated},
		{"episode", "Lantern.Harbor.2024.S01E02.1080p.WEB-DL.x264-BONNY", NotWantedKind},
		{"episode after resolution", "Lantern.Harbor.2024.1080p.S01E02E03.WEB-DL.x264-BONNY", NotWantedKind},
		{"x episode", "Lantern.Harbor.2024.1x02.1080p.WEB-DL.x264-BONNY", NotWantedKind},
		{"season pack", "Lantern.Harbor.2024.Season.2.1080p.WEB-DL.x264-BONNY", NotWantedKind},
		{"daily episode", "Lantern.Harbor.2024.03.19.1080p.WEB-DL.x264-BONNY", NotWantedKind},
		{"resolution inferred", "Lantern.Harbor.2024.WEB-DL.x264-BONNY", QualityNotAllowed},
		{"source only in group", "Lantern.Harbor.2024.1080p.x264-WEBDL", QualityNotAllowed},
		{"different source", "Lantern.Harbor.2024.1080p.WEBRip.x264-BONNY", QualityNotAllowed},
		{"oversized title", fixture.AcceptedTitle + strings.Repeat(" ", movie.MaxTitleBytes), Unparseable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := evaluate(t, c, release("r", tt.release), target(), Options{})
			got := codes(d, Fail)
			if tt.want == "" {
				if d.Verdict != Accept || !slices.Equal(d.Reasons(), []string{"Fill"}) || d.Score != 10 {
					t.Fatalf("verdict %s, reasons %v, score %d", d.Verdict, d.Reasons(), d.Score)
				}
				return
			}
			if d.Verdict != Reject || !slices.Equal(got, []Code{tt.want}) {
				t.Fatalf("fail codes = %v, want %v", got, tt.want)
			}
		})
	}
}
