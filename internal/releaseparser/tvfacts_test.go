package releaseparser

import (
	"os"
	"testing"
)

// The runtime TV parser must conform on every committed synthetic TV case.
func TestSyntheticTVCorpus(t *testing.T) {
	provenance := loadFixture(t, "provenance.json", func(file *os.File) (Provenance, error) {
		return LoadProvenance(file)
	})
	corpus := loadFixture(t, "tv.json", func(file *os.File) (Corpus, error) {
		return LoadCorpus(file, provenance)
	})
	report := Evaluate(corpus, TVFacts)
	if !report.Conforms() {
		for _, finding := range report.Findings {
			t.Errorf("%s %s: %s, want %s, got %s (%s)",
				finding.CaseID, finding.Axis, finding.Result, finding.Want, finding.Got, finding.Detail)
		}
	}
}

func TestTVFactsWithoutNumbering(t *testing.T) {
	facts, err := TVFacts("Harbor Signal 1080p WEB-DL x264-QUAY", Hints{})
	if err != nil {
		t.Fatal(err)
	}
	for axis, want := range map[string]string{"title": "null", "seasons": "[]", "full_season": "false"} {
		if got := string(facts.Structure[axis]); got != want {
			t.Errorf("%s = %s, want %s", axis, got, want)
		}
	}
	if got := string(facts.Attributes["group"]); got != `"QUAY"` {
		t.Errorf("group = %s", got)
	}
}
