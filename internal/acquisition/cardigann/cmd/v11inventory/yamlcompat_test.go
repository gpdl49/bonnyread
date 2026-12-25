package main

import (
	"errors"
	"testing"
)

func TestEscapedSlashDocuments(t *testing.T) {
	doc, ok := decodeDocument([]byte(`a: "x\/y\\/z\\\/w\n"
b: 'x\/y'
c: x\/y
d: |
  x\/y
"k\/": ["N\/A", after]
`))
	if !ok {
		t.Fatal("rejected")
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
	// The positions are those of the source text.
	if n := list.Content[1]; n.Line != 6 || n.Column != 17 {
		t.Errorf("position %d:%d", n.Line, n.Column)
	}
	for _, bad := range []string{`a: "\q"`, `a: "\/\q"`, `a: "\/"` + "\nb: \ue000", "a: [", "a: 1\n---\nb: 2"} {
		if _, ok := decodeDocument([]byte(bad)); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := scan("x.yml", []byte(`a: "\q"`)); !errors.Is(err, errDocument) {
		t.Fatal(err)
	}
}
