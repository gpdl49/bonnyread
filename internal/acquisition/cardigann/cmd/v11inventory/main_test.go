package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Generated independently with git write-tree on the synthetic fixture directory.
const syntheticTree = "0d0aa3febff67118b716ace64a8a31ecccb1bb4e"

func TestInventory(t *testing.T) {
	dir := filepath.Join("testdata", "synthetic")
	first, err := inventory(dir, syntheticTree)
	if err != nil {
		t.Fatal(err)
	}
	want := report{Tree: syntheticTree, Candidates: 6, Compiled: 2,
		FilesByMarker: map[string]int{"range": 2, "and": 1, ".Config": 1, "boolean constants": 1, "unclassified": 1},
		Files: []fileResult{
			{File: "alpha.yml", Candidates: 4, Compiled: 2, Failures: map[string]int{"unsupported": 2}, Markers: map[string]int{"range": 1, "and": 1, ".Config": 1, "boolean constants": 1}},
			{File: "beta.yaml", Candidates: 2, Failures: map[string]int{"unsupported": 1, "syntax": 1}, Markers: map[string]int{"range": 1, "unclassified": 1}},
		},
	}
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("got %#v; want %#v", first, want)
	}
	again, err := inventory(dir, syntheticTree)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(again)
	if string(a) != string(b) || strings.Contains(string(a), "suffix") {
		t.Fatal("unstable output or raw template data")
	}
}

func TestRejectUnverifiedInput(t *testing.T) {
	for _, pin := range []string{"master", "223d3b12", strings.Repeat("0", 40)} {
		if _, err := inventory("testdata/synthetic", pin); err == nil {
			t.Errorf("accepted %q", pin)
		}
	}
	dir := t.TempDir()
	if err := os.Symlink("testdata/synthetic/alpha.yml", filepath.Join(dir, "link.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := inventory(dir, syntheticTree); err == nil || !strings.Contains(err.Error(), "regular file") {
		t.Fatalf("symlink: %v", err)
	}
}

func TestRejectInvalidYAML(t *testing.T) {
	for _, input := range []string{"secret: [", "---\na: b\n---\nsecret: b", ""} {
		if _, err := scan("sample.yml", []byte(input)); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unexpected diagnostic %v", err)
		}
	}
}
