package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/contracttest"
)

type parserFloor struct {
	CorpusID         string `json:"corpus_id"`
	CorpusSHA256     string `json:"corpus_sha256"`
	ProvenanceSHA256 string `json:"provenance_sha256"`
	Counts           map[string]struct {
		Minimum int `json:"minimum"`
		Total   int `json:"total"`
	} `json:"counts"`
	KnownFailures map[string][]string `json:"known_failures"`
}

func TestRadarrRuntimeFloor(t *testing.T) {
	checkRadarrRuntimeFloor(t, runtimeProjection)
}

func checkRadarrRuntimeFloor(t *testing.T, projection contracttest.Projection) {
	t.Helper()
	export := os.Getenv("BONNYREAD_RADARR_EXPORT")
	if export == "" {
		t.Skip("set BONNYREAD_RADARR_EXPORT to a private local Arr export directory")
	}

	const fixtures = "../../../../testdata/release-parser"
	raw, err := os.ReadFile(filepath.Join(fixtures, "floors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var floor parserFloor
	if err := json.Unmarshal(raw, &floor); err != nil {
		t.Fatal(err)
	}
	provenance, err := releaseparser.LoadProvenance(readPinnedInput(t, filepath.Join(fixtures, "arr-provenance.json"), floor.ProvenanceSHA256))
	if err != nil {
		t.Fatal("pinned Arr provenance failed validation")
	}
	corpus, err := releaseparser.LoadCorpus(readPinnedInput(t, filepath.Join(export, "radarr-movie.json"), floor.CorpusSHA256), provenance)
	if err != nil {
		t.Fatal("pinned Radarr export failed validation")
	}
	if corpus.Kind != "movie" || corpus.ID != floor.CorpusID {
		t.Fatal("unexpected Radarr corpus identity")
	}
	checkReviewedExceptions(t, export, "radarr", floor.CorpusSHA256)

	report := releaseparser.Evaluate(corpus, projection.MovieFacts)
	counts := map[string]releaseparser.Counts{"structure": report.Structure, "combined": report.Combined}
	for axis, count := range report.Attributes {
		counts["attributes."+axis] = count
	}
	counts[impliedAccepted] = scoreImpliedAcceptance(corpus, projection.MovieFacts, &report)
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
		// Compare pairs so an improvement elsewhere cannot hide a regression
		// on a previously matching field of an already failing case.
		if finding.Result != releaseparser.Mismatch || !slices.Contains(floor.KnownFailures[finding.Axis], finding.CaseID) {
			t.Errorf("%s %s: new %s", finding.CaseID, finding.Axis, finding.Result)
		}
	}
}

// impliedAccepted counts cases that read a property of a context parse
// (ParseTitle or ParseMovieTitle, marked by the search_kind hint) without a
// rejected assertion. Upstream dereferences that result, which implies it was
// not rejected, so the parser must observe rejected as false. The corpus does
// not carry this implication, so earlier cases keep their exported shape.
const impliedAccepted = "implied.accepted"

func scoreImpliedAcceptance(corpus releaseparser.Corpus, parse releaseparser.ParseFunc, report *releaseparser.Report) releaseparser.Counts {
	var counts releaseparser.Counts
	for _, fixture := range corpus.Cases {
		if fixture.Hints.SearchKind == "" || fixture.Structure["rejected"] != nil {
			continue
		}
		counts.Total++
		facts, err := parse(fixture.Title, fixture.Hints)
		got := string(facts.Structure["rejected"])
		if err == nil && got == "false" {
			counts.Matching++
			continue
		}
		report.Findings = append(report.Findings, releaseparser.Finding{
			CaseID: fixture.ID, Axis: impliedAccepted, Result: releaseparser.Mismatch, Want: "false", Got: got,
		})
	}
	return counts
}

func readPinnedInput(t *testing.T, path, wantHash string) *bytes.Reader {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if gotHash := digest(raw); gotHash != wantHash {
		t.Fatalf("%s: SHA-256 %s, expected %s", filepath.Base(path), gotHash, wantHash)
	}
	return bytes.NewReader(raw)
}
