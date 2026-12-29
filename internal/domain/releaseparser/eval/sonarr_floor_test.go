package main

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/contracttest"
)

// TestSonarrRuntimeFloor scores the runtime TV parser against the pinned
// Sonarr ParserTests export. It logs only counts and case IDs (D24).
func TestSonarrRuntimeFloor(t *testing.T) {
	checkSonarrRuntimeFloor(t, runtimeProjection)
}

func checkSonarrRuntimeFloor(t *testing.T, projection contracttest.Projection) {
	t.Helper()
	export := os.Getenv("BONNYREAD_SONARR_EXPORT")
	if export == "" {
		export = os.Getenv("BONNYREAD_RADARR_EXPORT") // One export directory holds both corpora.
	}
	if export == "" {
		t.Skip("set BONNYREAD_SONARR_EXPORT to a private local Arr export directory")
	}

	const fixtures = "../../../../testdata/release-parser"
	raw, err := os.ReadFile(filepath.Join(fixtures, "sonarr-floors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var floor parserFloor
	if err := json.Unmarshal(raw, &floor); err != nil {
		t.Fatal(err)
	}
	if floor.ProvenanceSHA256 != "" {
		t.Fatal("sonarr-floors.json must not pin provenance; floors.json owns the digest")
	}
	// Both Arr floors share one provenance pin, recorded in floors.json.
	shared, err := os.ReadFile(filepath.Join(fixtures, "floors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var radarrFloor parserFloor
	if err := json.Unmarshal(shared, &radarrFloor); err != nil {
		t.Fatal(err)
	}
	provenance, err := releaseparser.LoadProvenance(readPinnedInput(t, filepath.Join(fixtures, "arr-provenance.json"), radarrFloor.ProvenanceSHA256))
	if err != nil {
		t.Fatal("pinned Arr provenance failed validation")
	}
	corpus, err := releaseparser.LoadCorpus(readPinnedInput(t, filepath.Join(export, "sonarr-tv.json"), floor.CorpusSHA256), provenance)
	if err != nil {
		t.Fatal("pinned Sonarr export failed validation")
	}
	if corpus.Kind != "tv" || corpus.ID != floor.CorpusID {
		t.Fatal("unexpected Sonarr corpus identity")
	}
	checkReviewedExceptions(t, export, "sonarr", floor.CorpusSHA256)

	report := releaseparser.Evaluate(corpus, projection.TVFacts)
	counts := map[string]releaseparser.Counts{"structure": report.Structure, "combined": report.Combined}
	for axis, count := range report.Attributes {
		counts["attributes."+axis] = count
	}
	counts[impliedAccepted] = scoreImpliedAcceptance(corpus, projection.TVFacts, &report)
	for _, field := range slices.Sorted(maps.Keys(counts)) {
		got := counts[field]
		want, ok := floor.Counts[field]
		if !ok {
			t.Errorf("%s is missing from the floor", field)
			continue
		}
		t.Logf("%s: %d/%d", field, got.Matching, got.Total)
		if got.Total != want.Total || got.Matching < want.Minimum {
			t.Errorf("%s: got %d/%d, require at least %d/%d", field, got.Matching, got.Total, want.Minimum, want.Total)
		}
	}
	for _, field := range slices.Sorted(maps.Keys(floor.Counts)) {
		if _, ok := counts[field]; !ok {
			t.Errorf("%s is missing from the projection", field)
		}
	}
	for _, finding := range report.Findings {
		if finding.Result != releaseparser.Mismatch || !slices.Contains(floor.KnownFailures[finding.Axis], finding.CaseID) {
			t.Errorf("%s %s: new %s", finding.CaseID, finding.Axis, finding.Result)
		}
	}
}
