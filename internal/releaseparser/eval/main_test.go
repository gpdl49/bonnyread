package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"

	"github.com/gpdl49/bonnyread/internal/releaseparser"
)

func TestExplicitCorpusFiles(t *testing.T) {
	directory := "../../../testdata/release-parser"
	var output bytes.Buffer
	err := runFiles(filepath.Join(directory, "provenance.json"), []string{
		filepath.Join(directory, "tv.json"), filepath.Join(directory, "movie.json"),
	}, &output)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	for _, kind := range []string{"tv", "movie"} {
		var report releaseparser.Report
		if err := decoder.Decode(&report); err != nil {
			t.Fatal(err)
		}
		if report.Kind != kind || report.Cases == 0 || report.Combined.Total != report.Cases {
			t.Fatalf("invalid report: %+v", report)
		}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("unexpected extra output: %v", err)
	}
}

func TestExplicitCorpusRejectsMissingInputs(t *testing.T) {
	if err := runFiles("missing.json", nil, io.Discard); err == nil {
		t.Fatal("empty corpus list accepted")
	}
	if err := runFiles("missing.json", []string{"missing.json"}, io.Discard); err == nil {
		t.Fatal("missing provenance accepted")
	}
	if err := runFiles("../../../testdata/release-parser/provenance.json", []string{"missing.json"}, io.Discard); err == nil {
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
