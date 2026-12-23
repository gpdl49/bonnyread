package openapi

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func sources(t *testing.T) [][]byte {
	t.Helper()
	out := make([][]byte, len(StagedSources))
	for i, name := range StagedSources {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = raw
	}
	return out
}

// The committed join is what go generate writes from the sources.
func TestStagedDocumentIsCurrent(t *testing.T) {
	joined, err := Join(StagedSources, sources(t))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(joined, Staged) {
		t.Fatal("p1-staged.yaml is stale: run go generate ./api/openapi/... and ./internal/httpapi/stagedcontract/...")
	}
}

// Every member of every source is in the join, unchanged.
func TestStagedDocumentKeepsEverySource(t *testing.T) {
	var joined map[string]any
	if err := yaml.Unmarshal(Staged, &joined); err != nil {
		t.Fatal(err)
	}
	for i, raw := range sources(t) {
		var source map[string]any
		if err := yaml.Unmarshal(raw, &source); err != nil {
			t.Fatal(err)
		}
		for _, section := range []string{"paths", "webhooks", EnumExtensions} {
			members, _ := source[section].(map[string]any)
			for name, value := range members {
				if got := joined[section].(map[string]any)[name]; !reflect.DeepEqual(got, value) {
					t.Errorf("%s: %s %q changed in the join", StagedSources[i], section, name)
				}
			}
		}
		components, _ := source["components"].(map[string]any)
		for kind, members := range components {
			for name, value := range members.(map[string]any) {
				if got := joined["components"].(map[string]any)[kind].(map[string]any)[name]; !reflect.DeepEqual(got, value) {
					t.Errorf("%s: components.%s %q changed in the join", StagedSources[i], kind, name)
				}
			}
		}
	}
}

func TestJoinRefusesConflicts(t *testing.T) {
	const head = "openapi: 3.1.0\ninfo: {title: T, version: '1'}\nsecurity: [{session: []}]\n"
	for name, tc := range map[string]struct {
		second, want string
	}{
		"path":      {head + "paths: {/a: {}}", `paths "/a" is defined twice`},
		"webhook":   {head + "webhooks: {w: {}}", `webhooks "w" is defined twice`},
		"component": {head + "components: {schemas: {S: {type: integer}}}", `schemas "S" is defined twice`},
		"enum":      {head + "x-enum-extensions: {'#/e': []}", `x-enum-extensions "#/e" is defined twice`},
		"security":  {"openapi: 3.1.0\ninfo: {title: T, version: '1'}\nsecurity: []", "another security"},
		"version":   {"openapi: 3.0.3\ninfo: {title: T, version: '1'}\nsecurity: [{session: []}]", "another openapi"},
		"title":     {"openapi: 3.1.0\ninfo: {version: '1'}\nsecurity: [{session: []}]", "no info.title"},
		"unknown":   {head + "tags: []", `top-level "tags" is not supported`},
	} {
		first := head + "paths: {/a: {}}\nwebhooks: {w: {}}\ncomponents: {schemas: {S: {type: string}}}\nx-enum-extensions: {'#/e': []}"
		if _, err := Join([]string{"a.yaml", "b.yaml"}, [][]byte{[]byte(first), []byte(tc.second)}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An identical component is shared, and an anchor never leaves its source.
	same := head + "components: {schemas: {S: &s {type: string}, T: *s}}"
	joined, err := Join([]string{"a.yaml", "b.yaml"}, [][]byte{[]byte(same), []byte(same)})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(joined, []byte("&s")) || bytes.Contains(joined, []byte("*s")) || bytes.Count(joined, []byte("type: string")) != 2 {
		t.Fatalf("joined:\n%s", joined)
	}
}
