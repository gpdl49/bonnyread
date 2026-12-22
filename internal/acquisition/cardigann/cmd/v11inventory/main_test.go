package main

import (
	"encoding/json"
	"errors"
	"fmt"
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
	first, err := inventory(dir, syntheticTree, false)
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
	again, err := inventory(dir, syntheticTree, false)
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
		if _, err := inventory("testdata/synthetic", pin, true); err == nil {
			t.Errorf("accepted %q", pin)
		}
	}
	dir := t.TempDir()
	if err := os.Symlink("testdata/synthetic/alpha.yml", filepath.Join(dir, "link.yml")); err != nil {
		t.Fatal(err)
	}
	if _, err := inventory(dir, syntheticTree, false); err == nil || !strings.Contains(err.Error(), "regular file") {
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

func TestSearchInputStrings(t *testing.T) {
	const fixture = `search:
  inputs:
    literal: plain
    "{{unsupported}}": &value "{{.Keywords}}"
    number: 4
    alias: *value
  paths:
    - inputs:
        nested: "{{unsupported}}"
        flag: true
    - path: "{{unsupported}}"
login:
  inputs:
    unrelated: "{{unsupported}}"
`
	r, err := scan("example.yml", []byte(fixture))
	if err != nil || r.SearchInputs != (inputCounts{Strings: 3, Compiled: 2}) {
		t.Fatalf("counts %+v, error %v", r.SearchInputs, err)
	}
}

func TestReportInvalid(t *testing.T) {
	dir := t.TempDir()
	var tree strings.Builder
	for _, f := range []struct{ name, data string }{{"a.yml", "broken: ["}, {"b.yml", "search: {inputs: {a: plain}}"}, {"c.yml", "---\na\n---\nb"}} {
		if err := os.WriteFile(filepath.Join(dir, f.name), []byte(f.data), 0600); err != nil {
			t.Fatal(err)
		}
		tree.WriteString("100644 " + f.name + "\x00")
		tree.Write(objectID("blob", []byte(f.data)))
	}
	pin := fmt.Sprintf("%x", objectID("tree", []byte(tree.String())))
	if _, err := inventory(dir, pin, false); !errors.Is(err, errDocument) {
		t.Fatalf("strict error %v", err)
	}
	r, err := inventory(dir, pin, true)
	if err != nil || !reflect.DeepEqual(r.RejectedYAML, []string{"a.yml", "c.yml"}) || len(r.Files) != 1 || r.SearchInputs != (inputCounts{1, 1}) {
		t.Fatalf("report %+v, error %v", r, err)
	}
}
