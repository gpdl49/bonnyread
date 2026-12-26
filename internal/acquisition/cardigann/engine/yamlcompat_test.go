package engine

// Escape cases ported from the closed duplicate PR #184. Definitions use the
// YAML 1.2 "\/" escape; yaml v4 decodes it and still rejects unknown escapes.

import (
	"bytes"
	"errors"
	"testing"

	yaml "go.yaml.in/yaml/v4"
)

func TestEscapedSlashDocuments(t *testing.T) {
	var doc yaml.Node
	if err := yaml.NewDecoder(bytes.NewReader([]byte(`a: "x\/y\\/z\\\/w\n"
b: 'x\/y'
c: x\/y
d: |
  x\/y
"k\/": ["N\/A", after]
`))).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	root := doc.Content[0]
	for key, want := range map[string]string{
		"a": "x/y\\/z\\/w\n", "b": `x\/y`, "c": `x\/y`, "d": "x\\/y\n",
	} {
		if got := field(root, key).Value; got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	list := field(root, "k/")
	if list == nil || list.Content[0].Value != "N/A" {
		t.Fatal("flow sequence")
	}
	if n := list.Content[1]; n.Line != 6 || n.Column != 17 {
		t.Errorf("position %d:%d", n.Line, n.Column)
	}
	for _, bad := range []string{`a: "\q"`, `a: "\/\q"`, "a: [", "a: 1\n---\nb: 2"} {
		if _, err := scan("x.yml", []byte(bad)); !errors.Is(err, errDocument) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
