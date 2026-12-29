package contracttest

import (
	"encoding/json"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"testing"
)

// Every title here is original and written for this test.
func TestRejectedObservation(t *testing.T) {
	for _, tc := range []struct {
		name, title string
		parse       releaseparser.ParseFunc
		want        bool
	}{
		{"movie with year", "Brass.Orchard.2011.1080p.BluRay.x264-QUAY", projection.MovieFacts, false},
		{"movie with late year", "Brass Orchard FRENCH BluRay 720p 2011 quay", projection.MovieFacts, false},
		{"movie with bracket year", "Brass Orchard [2011]", projection.MovieFacts, false},
		{"yearless movie", "Brass Orchard Notes", projection.MovieFacts, true},
		{"year-first movie", "2011 Brass Orchard", projection.MovieFacts, true},
		{"hashed movie", "0123456789abcdef0123456789abcdef", projection.MovieFacts, true},
		{"password yEnc post", `password - "brass orchard 2011" yEnc`, projection.MovieFacts, true},
		{"no letter or digit", "-- __ ..", projection.MovieFacts, true},
		{"TV numbering", "Brass.Orchard.S02E05.720p.WEB-DL-QUAY", projection.TVFacts, false},
		{"no TV numbering", "Brass Orchard Notes", projection.TVFacts, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts, err := tc.parse(tc.title, releaseparser.Hints{})
			if err != nil {
				t.Fatal(err)
			}
			want, _ := json.Marshal(tc.want)
			if got := string(facts.Structure["rejected"]); got != string(want) {
				t.Fatalf("rejected = %s, want %s", got, want)
			}
		})
	}
}

// A rejected movie keeps Bonnyread's yearless observations, while a rejected
// TV title observes absence on the other structure axes.
func TestRejectedTitlesKeepObservations(t *testing.T) {
	tv, err := projection.TVFacts("Brass Orchard Notes 1080p WEB-DL x264-QUAY", releaseparser.Hints{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(tv.Structure["title"]) + string(tv.Structure["rejected"]); got != "nulltrue" {
		t.Errorf("TV title and rejected = %s", got)
	}
	facts, err := projection.MovieFacts("Brass Orchard Notes 1080p WEB-DL x264-QUAY", releaseparser.Hints{})
	if err != nil {
		t.Fatal(err)
	}
	for section, want := range map[string]map[string]string{
		"structure":  {"rejected": "true", "title": `"Brass Orchard Notes"`, "year": "null"},
		"attributes": {"resolution": "1080", "group": `"QUAY"`},
	} {
		axes := facts.Structure
		if section == "attributes" {
			axes = facts.Attributes
		}
		for axis, value := range want {
			if got := string(axes[axis]); got != value {
				t.Errorf("%s.%s = %s, want %s", section, axis, got, value)
			}
		}
	}
}

func TestEvaluateComparesRejected(t *testing.T) {
	for _, tc := range []struct {
		name, want, got string
		result          releaseparser.Result
	}{
		{"rejection observed", "true", "true", releaseparser.Match},
		{"acceptance observed", "false", "false", releaseparser.Match},
		{"rejection missed", "true", "false", releaseparser.Mismatch},
		{"over-rejection", "false", "true", releaseparser.Mismatch},
		{"invalid observation", "true", `"yes"`, releaseparser.InvalidObservation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, kind := range []string{"movie", "tv"} {
				corpus := releaseparser.Corpus{Kind: kind, Cases: []releaseparser.Case{{
					ID: "rejected", Facts: releaseparser.Facts{Structure: releaseparser.Axes{"rejected": json.RawMessage(tc.want)}},
				}}}
				report := releaseparser.Evaluate(corpus, func(string, releaseparser.Hints) (releaseparser.Facts, error) {
					return releaseparser.Facts{Structure: releaseparser.Axes{"rejected": json.RawMessage(tc.got)}}, nil
				})
				got := releaseparser.Match
				if len(report.Findings) > 0 {
					got = report.Findings[0].Result
				}
				if got != tc.result || report.Structure.Total != 1 {
					t.Fatalf("%s: got %q, want %q: %+v", kind, got, tc.result, report)
				}
			}
		})
	}
}
