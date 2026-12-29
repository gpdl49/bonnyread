package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

func TestExplicitCorpusFiles(t *testing.T) {
	directory := "../../../../testdata/release-parser"
	var output bytes.Buffer
	err := runFiles(filepath.Join(directory, "provenance.json"), []string{
		filepath.Join(directory, "tv.json"), filepath.Join(directory, "movie.json"),
	}, false, &output)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	var outputReport evaluation
	if err := decoder.Decode(&outputReport); err != nil {
		t.Fatal(err)
	}
	if len(outputReport.Corpora) != 2 || len(outputReport.Engines) != 4 {
		t.Fatalf("incomplete comparison: %+v", outputReport)
	}
	wantCandidates := map[string][]string{
		"tv":    {"stock-rls", "arr-cascade", "rls-hybrid"},
		"movie": {"runtime-movie"},
	}
	for index, kind := range []string{"tv", "movie"} {
		corpus := outputReport.Corpora[index]
		var names []string
		for _, report := range corpus.Implementations {
			names = append(names, report.Name)
		}
		if corpus.Kind != kind || corpus.Cases == 0 || !slices.Equal(names, wantCandidates[kind]) || len(corpus.SHA256) != 64 {
			t.Fatalf("invalid corpus report: %+v", corpus)
		}
		for _, report := range corpus.Implementations {
			if report.Combined.Total != corpus.Cases || len(report.Findings) != 0 ||
				report.Invalid != 0 || report.ParseErrors != 0 || report.P50NS < 1 || report.P99NS < report.P50NS {
				t.Fatalf("invalid comparison for %s: %+v", kind, report)
			}
		}
	}
	for _, engine := range outputReport.Engines[1:3] {
		if engine.CascadeRules == nil || *engine.CascadeRules != len(engine.Patterns) || engine.RE2CompilesUnchanged == nil ||
			engine.NeedsRegexp2 == nil || *engine.RE2CompilesUnchanged+*engine.NeedsRegexp2 != *engine.CascadeRules ||
			*engine.RE2CompilesUnchanged == 0 || *engine.NeedsRegexp2 == 0 {
			t.Fatalf("invalid engine inventory: %+v", engine)
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected extra output: %v", err)
	}
}

func TestExplicitCorpusRejectsMissingInputs(t *testing.T) {
	if err := runFiles("missing.json", nil, false, io.Discard); err == nil {
		t.Fatal("empty corpus list accepted")
	}
	if err := runFiles("missing.json", []string{"missing.json"}, false, io.Discard); err == nil {
		t.Fatal("missing provenance accepted")
	}
	if err := runFiles("../../../../testdata/release-parser/provenance.json", []string{"missing.json"}, false, io.Discard); err == nil {
		t.Fatal("missing corpus accepted")
	}
}

func TestAdapterDoesNotInventUnsupportedStructure(t *testing.T) {
	facts, err := stockRLS("Invented.Show.S01E02E03.1080p.WEB-DL-GROUP", releaseparser.Hints{})
	if err != nil {
		t.Fatal(err)
	}
	for _, axis := range []string{"absolute_numbers", "multi_season", "full_season", "tmdb_id"} {
		if _, ok := facts.Structure[axis]; ok {
			t.Fatalf("invented observation for %s", axis)
		}
	}
}

func TestAdapterUsesNullForAbsentTitle(t *testing.T) {
	facts, err := stockRLS("", releaseparser.Hints{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(facts.Structure["title"]); got != "null" {
		t.Fatalf("absent title = %s, want null", got)
	}
}

func TestCascadeProjection(t *testing.T) {
	parser, err := newCascade()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		title string
		kind  string
		want  map[string]string
	}{
		// Unhinted entries without TV numbering reach the frozen movie fallback.
		{"Aubépine.Lake.2024.1080p.WEB-DL.H.264-CEDAR", "", map[string]string{
			"title": `"Aubépine Lake"`, "year": "2024", "source": `"webdl"`, "resolution": "1080",
			"codec": `"h264"`, "group": `"CEDAR"`,
			"revision": `{"real":0,"version":1,"is_repack":false}`,
		}},
		{"Écluse.Diaries.S01E02-E04.TRUEFRENCH.2160p.BluRay.Remux.DV.h265-LOCK-NZBGeek", "tv", map[string]string{
			"title": `"Écluse Diaries"`, "seasons": "[1]", "episodes": "[2,3,4]",
			"modifier": `"remux"`, "hdr": `["dolby_vision"]`, "language": `["fr"]`, "group": `"LOCK"`,
		}},
		{"Écluse.Diaries.2024-02-29.720p", "tv", map[string]string{"air_date": `"2024-02-29"`}},
		{"Écluse.Diaries.S02.720p", "tv", map[string]string{"seasons": "[2]", "episodes": "[]", "full_season": "true"}},
		{"[Riverside] Écluse Diaries - 09v2 [720p][0123ABCD].mkv", "tv", map[string]string{
			"absolute_numbers": "[9]", "group": `"Riverside"`, "hash": `"0123ABCD"`,
			"revision": `{"real":0,"version":2,"is_repack":false}`,
		}},
	}
	for _, test := range tests {
		t.Run(test.title, func(t *testing.T) {
			facts, err := parser.parse(test.title, releaseparser.Hints{SearchKind: test.kind})
			if err != nil {
				t.Fatal(err)
			}
			for axis, want := range test.want {
				got := facts.Structure[axis]
				if got == nil {
					got = facts.Attributes[axis]
				}
				if string(got) != want {
					t.Errorf("%s = %s, want %s", axis, got, want)
				}
			}
		})
	}
}

func TestHybridUsesStockAttributesAndCascadeNumbering(t *testing.T) {
	parser, err := newCascade()
	if err != nil {
		t.Fatal(err)
	}
	const title = "Écluse.Diaries.S02E03E04.HDTV-xTRA"
	hints := releaseparser.Hints{SearchKind: "tv"}
	stock, err := stockRLS(title, hints)
	if err != nil {
		t.Fatal(err)
	}
	hybrid, err := parser.parseHybrid(title, hints)
	if err != nil {
		t.Fatal(err)
	}
	if string(hybrid.Structure["episodes"]) != "[3,4]" {
		t.Fatalf("numbering = %s", hybrid.Structure["episodes"])
	}
	if len(stock.Attributes) != len(hybrid.Attributes) {
		t.Fatal("hybrid changed the set of stock attributes")
	}
	for axis, want := range stock.Attributes {
		if !bytes.Equal(hybrid.Attributes[axis], want) {
			t.Errorf("%s = %s, want %s", axis, hybrid.Attributes[axis], want)
		}
	}
}

func TestTitleCandidatesDoNotParsePaths(t *testing.T) {
	path := releaseparser.Hints{SearchKind: "tv", Entry: releaseparser.EntryPath}
	facts, err := titlesOnly(stockRLS)(`/tv/Invented.Show.S01E02.1080p.WEB-DL-GROUP/abc.mkv`, path)
	if err != nil || len(facts.Structure)+len(facts.Attributes) != 0 {
		t.Fatalf("path entry observed: %+v, %v", facts, err)
	}
	folder := releaseparser.Hints{SearchKind: "movie", Entry: releaseparser.EntryFolder}
	facts, err = titlesOnly(stockRLS)("2001 Invented Film 1080p WEB-DL-GROUP", folder)
	if err != nil || len(facts.Structure)+len(facts.Attributes) != 0 {
		t.Fatalf("folder entry observed: %+v, %v", facts, err)
	}
	facts, err = titlesOnly(stockRLS)("Invented.Show.S01E02.1080p.WEB-DL-GROUP", releaseparser.Hints{SearchKind: "tv"})
	if err != nil || len(facts.Structure) == 0 {
		t.Fatalf("title entry not observed: %+v, %v", facts, err)
	}
}
