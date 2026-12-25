package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const testDefinitionSchema = `{
  "$schema": "https://json-schema.org/draft/2019-09/schema",
  "type": "object",
  "required": ["search"],
  "additionalProperties": false,
  "properties": {"search": {"$ref": "#/$defs/search"}},
  "$defs": {"search": {
    "type": "object",
    "required": ["paths"],
    "additionalProperties": false,
    "properties": {
      "paths": {"type": "array", "items": {"type": "string", "format": "uri"}},
      "categories": {"type": "object", "additionalProperties": false,
        "patternProperties": {"^[0-9]+$": {"const": "Film"}}},
      "case": {"type": "object", "additionalProperties": {"type": "string"}}
    }
  }}
}`

func TestDefinitionSchema(t *testing.T) {
	schema, err := compileDefinitionSchema([]byte(testDefinitionSchema))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, yaml string
		errors     int
		warnings   int
		first      validationIssue
	}{
		{name: "valid", yaml: "search:\n  paths: [https://example.invalid/]\n  categories: {42: Film}\n  case: {False: fallback}\n"},
		{name: "missing", yaml: "search: {}", errors: 1, first: validationIssue{1, 9, "required", false}},
		{name: "nested type", yaml: "search:\n  paths: [true]", errors: 1, first: validationIssue{2, 11, "type", false}},
		{name: "nested format", yaml: "search:\n  paths: [private-value]", errors: 1, first: validationIssue{2, 11, "format", false}},
		{name: "unknown", yaml: "search:\n  paths: []\n  private-key: private-value", warnings: 1, first: validationIssue{3, 16, "unknown-key", true}},
		{name: "root type", yaml: "[]", errors: 1, first: validationIssue{1, 1, "type", false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := scanWithOptions("test.yml", []byte(tc.yaml), scanOptions{schema: schema})
			if err != nil {
				t.Fatal(err)
			}
			r := report{Files: []fileResult{file}}
			wantFailures := 0
			if tc.errors > 0 {
				wantFailures = 1
			}
			v := file.Validation
			count := tc.errors + tc.warnings
			if v.Errors != tc.errors || v.Warnings != tc.warnings || len(v.Issues) != count ||
				(count > 0 && v.Issues[0] != tc.first) || r.failedFiles() != wantFailures {
				t.Fatalf("unexpected validation result: %+v", v)
			}
			data, err := json.Marshal(r)
			if err != nil || strings.Contains(string(data), "private-") {
				t.Fatalf("unexpected report %s, error %v", data, err)
			}
		})
	}
}

func TestValidationIssueLimit(t *testing.T) {
	schema, err := compileDefinitionSchema([]byte(testDefinitionSchema))
	if err != nil {
		t.Fatal(err)
	}
	var doc strings.Builder
	for i := range 50 {
		fmt.Fprintf(&doc, "key%d: data\n", i)
	}
	doc.WriteString("search: {paths: [false]}\n")
	var first []byte
	for range 8 {
		file, err := scanWithOptions("test.yml", []byte(doc.String()), scanOptions{schema: schema})
		if err != nil {
			t.Fatal(err)
		}
		v := file.Validation
		if v.Errors != 1 || v.Warnings != 50 || len(v.Issues) != maxValidationIssues ||
			v.Issues[0].Kind != "type" || v.Issues[1].Line != 1 {
			t.Fatalf("unexpected validation result: %+v", v)
		}
		encoded, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if first != nil && !slices.Equal(first, encoded) {
			t.Fatal("validation report changes between runs")
		}
		first = encoded
	}
}

func TestInventoryValidationSeparatesYAMLFailures(t *testing.T) {
	dir := t.TempDir()
	var tree strings.Builder
	files := []struct{ name, content string }{
		{"a.yml", "broken: ["},
		{"b.yml", "search: {paths: [], paths: []}"},
		{"c.yml", "search: {paths: &paths []}\ncopy: *paths"},
		{"d.yml", "search: {paths: [false]}"},
		{"e.yml", "search: {paths: []}"},
		{"f.yml", "search: " + strings.Repeat("[", maxDefinitionDepth) + "0" + strings.Repeat("]", maxDefinitionDepth)},
		{"g.yml", "search: {paths: [], categories: {42: Film, '42': Film}}"},
		{"h.yml", "search: {paths: [], label: '{{no-such-action}}'}"},
		{"schema.json", testDefinitionSchema},
	}
	for _, f := range files {
		data := []byte(f.content)
		if err := os.WriteFile(filepath.Join(dir, f.name), data, 0600); err != nil {
			t.Fatal(err)
		}
		tree.WriteString("100644 " + f.name + "\x00")
		tree.Write(objectID("blob", data))
	}
	pin := fmt.Sprintf("%x", objectID("tree", []byte(tree.String())))
	r, err := inventoryWithOptions(dir, pin, true, scanOptions{validate: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"invalid-document", "duplicate-key", "alias", "limit", "duplicate-key"}
	if len(r.YAMLFailures) != len(want) || len(r.Files) != 3 || r.failedFiles() != 7 || r.Files[0].Validation.Errors != 1 {
		t.Fatalf("report %+v", r)
	}
	for i, f := range r.YAMLFailures {
		if f.File != r.RejectedYAML[i] || f.Kind != want[i] {
			t.Fatalf("YAML failure %+v, expected %s", f, want[i])
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "schema.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := inventoryWithOptions(dir, pin, true, scanOptions{validate: true}); err == nil ||
		err.Error() != "directory does not match expected Git tree" {
		t.Fatalf("modified schema should fail tree verification: %v", err)
	}
}

func TestInvalidDefinitionSchemas(t *testing.T) {
	for _, data := range [][]byte{
		nil,
		[]byte(`{"type":`),
		[]byte(`{"type":"unknown"}`),
		[]byte(`{"$ref":"https://example.invalid/private-schema.json"}`),
		[]byte(`{"$ref":"file:///private-schema.json"}`),
		[]byte(`{"$ref":"#/$defs/private-schema"}`),
	} {
		if _, err := compileDefinitionSchema(data); err == nil || strings.Contains(err.Error(), "private-schema") {
			t.Fatalf("unexpected schema error: %v", err)
		}
	}
}
