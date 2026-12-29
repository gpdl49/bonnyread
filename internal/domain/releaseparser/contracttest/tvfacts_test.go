package contracttest

import (
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"os"
	"testing"
)

// The runtime TV parser must conform on every committed synthetic TV case.
func TestSyntheticTVCorpus(t *testing.T) {
	provenance := loadFixture(t, "provenance.json", func(file *os.File) (releaseparser.Provenance, error) {
		return releaseparser.LoadProvenance(file)
	})
	corpus := loadFixture(t, "tv.json", func(file *os.File) (releaseparser.Corpus, error) {
		return releaseparser.LoadCorpus(file, provenance)
	})
	report := releaseparser.Evaluate(corpus, projection.TVFacts)
	if !report.Conforms() {
		for _, finding := range report.Findings {
			t.Errorf("%s %s: %s, want %s, got %s (%s)",
				finding.CaseID, finding.Axis, finding.Result, finding.Want, finding.Got, finding.Detail)
		}
	}
}

func TestTVFactsWithoutNumbering(t *testing.T) {
	facts, err := projection.TVFacts("Harbor Signal 1080p WEB-DL x264-QUAY", releaseparser.Hints{})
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

// A path entry is parsed by tv.ParsePath; attributes come from the name the
// release was read from, here the directory joined with a hashed file name.
func TestTVFactsPathEntry(t *testing.T) {
	const path = `D:\drop\Harbor.Signal.S02E05.720p.HDTV.x264-QUAY\4f1c9a7e2b6d8053a1e7c4b9f02d6e8a1b3c5d7e.mkv`
	facts, err := projection.TVFacts(path, releaseparser.Hints{SearchKind: "tv", Entry: releaseparser.EntryPath})
	if err != nil {
		t.Fatal(err)
	}
	for axis, want := range map[string]string{"title": `"Harbor Signal"`, "seasons": "[2]", "episodes": "[5]", "rejected": "false"} {
		if got := string(facts.Structure[axis]); got != want {
			t.Errorf("%s = %s, want %s", axis, got, want)
		}
	}
	for axis, want := range map[string]string{"group": `"QUAY"`, "source": `"hdtv"`, "resolution": "720"} {
		if got := string(facts.Attributes[axis]); got != want {
			t.Errorf("%s = %s, want %s", axis, got, want)
		}
	}
	// Without the hint the path is a release title.
	title, err := projection.TVFacts(path, releaseparser.Hints{SearchKind: "tv"})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(title.Structure["title"]); got == `"Harbor Signal"` {
		t.Errorf("title entry read the path as a path: %s", got)
	}
}

// Sonarr reads quality and group from a reversed name after turning it around.
func TestTVFactsReversedNameAttributes(t *testing.T) {
	facts, err := projection.TVFacts("YAUQ-462x.LD-BEW.p0801.30E20S.langiS.robraH.mkv", releaseparser.Hints{})
	if err != nil {
		t.Fatal(err)
	}
	for axis, want := range map[string]string{"group": `"QUAY"`, "source": `"webdl"`, "resolution": "1080"} {
		if got := string(facts.Attributes[axis]); got != want {
			t.Errorf("%s = %s, want %s", axis, got, want)
		}
	}
}
