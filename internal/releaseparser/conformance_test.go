package releaseparser

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtureDirectory = "../../testdata/release-parser"

func loadFixture[T any](t *testing.T, name string, load func(*os.File) (T, error)) T {
	t.Helper()
	path := filepath.Join(fixtureDirectory, name)
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	value, err := load(file)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return value
}

func TestGoldenCorpus(t *testing.T) {
	provenance := loadFixture(t, "provenance.json", func(file *os.File) (Provenance, error) {
		return LoadProvenance(file)
	})
	for _, kind := range []string{"movie", "tv"} {
		t.Run(kind, func(t *testing.T) {
			corpus := loadFixture(t, kind+".json", func(file *os.File) (Corpus, error) {
				return LoadCorpus(file, provenance)
			})
			if corpus.Kind != kind {
				t.Fatalf("corpus kind %q, want %q", corpus.Kind, kind)
			}

			// A corpus round trip exercises the harness, independent of a
			// candidate's ability to parse the fixtures.
			next := 0
			report := Evaluate(corpus, func(title string, hints Hints) (Facts, error) {
				fixture := corpus.Cases[next]
				if title != fixture.Title || hints.SearchKind != fixture.Hints.SearchKind ||
					hints.Adult != fixture.Hints.Adult || strings.Join(hints.KindHints, ",") != strings.Join(fixture.Hints.KindHints, ",") {
					t.Fatalf("unexpected parser input for case %q", fixture.ID)
				}
				next++
				return fixture.Facts, nil
			})
			if next != len(corpus.Cases) || !report.Conforms() || report.Structure.Total == 0 {
				t.Fatalf("incomplete corpus round trip: %+v", report)
			}
			for _, axis := range []string{"source", "resolution", "modifier", "codec", "hdr", "language", "group", "revision"} {
				counts := report.Attributes[axis]
				if counts.Total == 0 || counts.Total != counts.Matching {
					t.Errorf("axis %q lacks a successful round trip: %+v", axis, counts)
				}
			}
			t.Logf("%s: %d cases, %d structure cases, attribute counts %+v", report.CorpusID,
				report.Cases, report.Structure.Total, report.Attributes)
		})
	}
}

func TestEvaluate(t *testing.T) {
	fixture := Case{
		ID: "sample",
		Facts: Facts{
			Structure:  Axes{"title": json.RawMessage(`"Synthetic"`)},
			Attributes: Axes{"group": json.RawMessage("null"), "resolution": json.RawMessage("1080")},
		},
		ExpectedDifferences: map[string]ExpectedDifference{
			"attributes.resolution": {Actual: json.RawMessage("720"), Reason: "example discrepancy", Issue: "https://example.invalid/issues/1"},
		},
	}
	corpus := Corpus{ID: "report", Kind: "movie", Cases: []Case{fixture}}
	for _, tc := range []struct {
		name       string
		attributes Axes
		err        error
		findings   []Result
	}{
		{"exact difference", Axes{"group": json.RawMessage("null"), "resolution": json.RawMessage("720")}, nil, []Result{ExpectedMismatch}},
		{"stale difference", Axes{"group": json.RawMessage("null"), "resolution": json.RawMessage("1080")}, nil, []Result{UnexpectedMatch}},
		{"missing is distinct from null", Axes{"resolution": json.RawMessage("720")}, nil, []Result{Unsupported, ExpectedMismatch}},
		{"mismatch and invalid value", Axes{"group": json.RawMessage(`"Synthetic"`), "resolution": json.RawMessage(`"720"`)}, nil, []Result{Mismatch, InvalidObservation}},
		{"different deviation", Axes{"group": json.RawMessage("null"), "resolution": json.RawMessage("2160")}, nil, []Result{Mismatch}},
		{"candidate error", fixture.Attributes, errors.New("timed out"), []Result{ParseError}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := Evaluate(corpus, func(string, Hints) (Facts, error) {
				return Facts{Structure: fixture.Structure, Attributes: tc.attributes}, tc.err
			})
			wantConformance := len(tc.findings) == 1 && tc.findings[0] == ExpectedMismatch
			if report.Conforms() != wantConformance || len(report.Findings) != len(tc.findings) {
				t.Fatalf("unexpected report: %+v", report)
			}
			for i, want := range tc.findings {
				if got := report.Findings[i].Result; got != want {
					t.Errorf("finding %d: %q, want %q", i, got, want)
				}
			}
			if tc.err != nil && (report.ParseErrors != 1 || report.Structure.Matching != 0 ||
				report.Attributes["resolution"].Matching != 0 || report.Attributes["resolution"].Total != 1) {
				t.Fatalf("parse error must count against the attempted assertions: %+v", report)
			}
		})
	}
}

func TestNearestRank(t *testing.T) {
	samples := []time.Duration{1, 2, 3, 4}
	if got := nearestRank(samples, 50); got != 2 {
		t.Errorf("p50 = %v, want 2 ns", got)
	}
	if got := nearestRank(samples, 99); got != 4 {
		t.Errorf("p99 = %v, want 4 ns", got)
	}
}

func TestEvaluateComparesSets(t *testing.T) {
	corpus := Corpus{Kind: "tv", Cases: []Case{{
		ID: "sets",
		Facts: Facts{
			Structure: Axes{"episodes": json.RawMessage(`[7,8,9]`)},
			Attributes: Axes{
				"hdr":            json.RawMessage(`["hdr10","dolby_vision"]`),
				"language":       json.RawMessage(`["en","fr"]`),
				"hardcoded_subs": json.RawMessage(`["es","de"]`),
			},
		},
	}}}
	report := Evaluate(corpus, func(string, Hints) (Facts, error) {
		return Facts{
			Structure: Axes{"episodes": json.RawMessage(`[9,7,8]`)},
			Attributes: Axes{
				"hdr":            json.RawMessage(`["dolby_vision","hdr10"]`),
				"language":       json.RawMessage(`["fr","en"]`),
				"hardcoded_subs": json.RawMessage(`["de","es"]`),
			},
		}, nil
	})
	if !report.Conforms() || report.Combined.Matching != 1 {
		t.Fatalf("reordered sets must conform: %+v", report)
	}
}

func TestEvaluateComparesPartialRevision(t *testing.T) {
	for _, tc := range []struct {
		name, want, got string
		result          Result
	}{
		{"version only ignores real and repack", `{"version":2}`, `{"real":1,"version":2,"is_repack":true}`, Match},
		{"real only", `{"real":1}`, `{"real":1,"version":1,"is_repack":false}`, Match},
		{"asserted field differs", `{"version":2,"is_repack":true}`, `{"real":0,"version":2,"is_repack":false}`, Mismatch},
		{"observation lacks an asserted field", `{"version":2,"real":0}`, `{"version":2}`, Mismatch},
		{"complete revision stays exact", `{"real":0,"version":1,"is_repack":false}`, `{"real":1,"version":1,"is_repack":false}`, Mismatch},
		{"null observation", `{"version":1}`, `null`, Mismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			corpus := Corpus{Kind: "movie", Cases: []Case{{
				ID: "revision", Facts: Facts{Attributes: Axes{"revision": json.RawMessage(tc.want)}},
			}}}
			report := Evaluate(corpus, func(string, Hints) (Facts, error) {
				return Facts{Attributes: Axes{"revision": json.RawMessage(tc.got)}}, nil
			})
			got := Match
			if len(report.Findings) > 0 {
				got = report.Findings[0].Result
			}
			if got != tc.result || report.Attributes["revision"].Total != 1 {
				t.Fatalf("got %q, want %q: %+v", got, tc.result, report)
			}
		})
	}
}

func TestEvaluateComparesLanguageContains(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		got        json.RawMessage
		result     Result
	}{
		{"listed language among others", `["fr"]`, json.RawMessage(`["en","fr"]`), Match},
		{"every listed language present", `["en","fr"]`, json.RawMessage(`["fr","de","en"]`), Match},
		{"listed Unknown sentinel", `["Unknown"]`, json.RawMessage(`["Unknown"]`), Match},
		{"one listed language missing", `["en","fr"]`, json.RawMessage(`["fr"]`), Mismatch},
		{"only Unknown observed", `["fr"]`, json.RawMessage(`["Unknown"]`), Mismatch},
		{"null observation", `["fr"]`, json.RawMessage(`null`), Mismatch},
		{"empty observation", `["fr"]`, json.RawMessage(`[]`), Mismatch},
		{"invalid observation", `["fr"]`, json.RawMessage(`["French"]`), InvalidObservation},
		{"language not observed", `["fr"]`, nil, Unsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			corpus := Corpus{Kind: "movie", Cases: []Case{{
				ID: "contains", Facts: Facts{Attributes: Axes{"language_contains": json.RawMessage(tc.want)}},
			}}}
			report := Evaluate(corpus, func(string, Hints) (Facts, error) {
				attributes := Axes{"language_contains": json.RawMessage(`["fr"]`)} // never read: scored against language
				if tc.got != nil {
					attributes["language"] = tc.got
				}
				return Facts{Attributes: attributes}, nil
			})
			got := Match
			if len(report.Findings) > 0 {
				got = report.Findings[0].Result
			}
			if got != tc.result || report.Attributes["language_contains"].Total != 1 {
				t.Fatalf("got %q, want %q: %+v", got, tc.result, report)
			}
		})
	}
}

func TestLanguageContainsExpectedDifference(t *testing.T) {
	corpus := Corpus{Kind: "movie", Cases: []Case{{
		ID:    "contains",
		Facts: Facts{Attributes: Axes{"language_contains": json.RawMessage(`["fr"]`)}},
		ExpectedDifferences: map[string]ExpectedDifference{"attributes.language_contains": {
			Actual: json.RawMessage(`["de"]`), Reason: "pending", Issue: "https://github.com/Radarr/Radarr/issues/1",
		}},
	}}}
	for _, tc := range []struct {
		got    string
		result Result
	}{
		{`["de"]`, ExpectedMismatch},
		{`["en"]`, Mismatch},
		{`["de","fr"]`, UnexpectedMatch},
	} {
		report := Evaluate(corpus, func(string, Hints) (Facts, error) {
			return Facts{Attributes: Axes{"language": json.RawMessage(tc.got)}}, nil
		})
		if len(report.Findings) != 1 || report.Findings[0].Result != tc.result {
			t.Fatalf("observed %s: got %+v, want %q", tc.got, report.Findings, tc.result)
		}
	}
}
