package main

import (
	"bytes"
	"io"
	"strings"

	"gopkg.in/yaml.v3"
)

// Prowlarr loads definitions with YamlDotNet, which accepts the YAML 1.2
// escape \/ in double-quoted scalars. yaml.v3 follows YAML 1.1 and rejects it
// as an unknown escape character. This is the only escape treated here.
//
// A document that yaml.v3 rejects is decoded again with each candidate \/
// replaced by two private-use characters, which mean nothing to YAML. The
// decoder then reports each scalar's style: double-quoted scalars get "/" and
// all others get the original two characters back. Both spellings are two
// characters wide, so node lines and columns do not move.

const slashMarker = "\ue000\ue001"

// decodeDocument decodes exactly one YAML document.
func decodeDocument(data []byte) (*yaml.Node, bool) {
	if doc, ok := decodeYAML(data); ok {
		return doc, true
	}
	if bytes.ContainsAny(data, slashMarker) {
		return nil, false
	}
	marked, changed := markEscapedSlashes(data)
	if !changed {
		return nil, false
	}
	doc, ok := decodeYAML(marked)
	if ok {
		restoreSlashes(doc)
	}
	return doc, ok
}

func decodeYAML(data []byte) (*yaml.Node, bool) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(new(yaml.Node)) != io.EOF {
		return nil, false
	}
	return &doc, true
}

// markEscapedSlashes replaces each \/ whose backslash is not itself escaped,
// that is, one ending an odd run of backslashes.
func markEscapedSlashes(data []byte) ([]byte, bool) {
	out := make([]byte, 0, len(data))
	run, changed := 0, false
	for _, c := range data {
		if c == '/' && run%2 == 1 {
			out = append(out[:len(out)-1], slashMarker...)
			run, changed = 0, true
			continue
		}
		if c == '\\' {
			run++
		} else {
			run = 0
		}
		out = append(out, c)
	}
	return out, changed
}

// restoreSlashes visits physical nodes without expanding aliases.
func restoreSlashes(node *yaml.Node) {
	replacement := `\/`
	if node.Style&yaml.DoubleQuotedStyle != 0 {
		replacement = "/"
	}
	node.Value = strings.ReplaceAll(node.Value, slashMarker, replacement)
	for _, child := range node.Content {
		restoreSlashes(child)
	}
}
