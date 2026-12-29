package feed

import (
	"bytes"
	"io"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// SupportedSchemaVersions is the engine's Supported set (ACQ-047).
var SupportedSchemaVersions = []int{11}

// Meta is the definition metadata stored beside the body (03-acquisition §18).
type Meta struct {
	ID           string   `json:"id,omitempty"`
	Name         string   `json:"name,omitempty"`
	Type         string   `json:"type,omitempty"`
	Language     string   `json:"language,omitempty"`
	Links        []string `json:"links,omitempty"`
	LegacyLinks  []string `json:"legacylinks,omitempty"`
	Replaces     []string `json:"replaces,omitempty"`
	RequestDelay float64  `json:"requestDelay,omitempty"`
	// Tombstone is set for an IRC definition that retires its id (ACQ-051).
	Tombstone *Tombstone `json:"tombstone,omitempty"`
}

// Tombstone records why an IRC definition id was retired and its successor.
type Tombstone struct {
	Reason  string `json:"reason,omitempty"`
	AliasOf string `json:"aliasOf,omitempty"`
}

// Result is the validation outcome of one file. Errors and warnings are
// fixed codes, so reports never echo definition text.
type Result struct {
	DefID    string   `json:"id"`
	Valid    bool     `json:"valid"`
	Errors   []string `json:"errors,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
	Meta     Meta     `json:"meta"`
}

// IsDefinition reports whether a feed file is a definition rather than a
// support file such as schema.json.
func IsDefinition(name string) bool { return strings.HasSuffix(name, ".yml") }

// Validate checks one definition file (ACQ-046): strict single-document YAML,
// the id matching the file name, the required top-level blocks, every
// template compiling and every regexp/re_replace filter pattern compiling on
// regexp2. Unknown keys are not errors (ACQ-028).
func Validate(name string, data []byte) Result {
	r := Result{DefID: strings.TrimSuffix(name, ".yml")}
	fail := func(code string) Result { r.Errors = append(r.Errors, code); return r }
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(new(yaml.Node)) != io.EOF {
		return fail("yaml")
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fail("document")
	}
	// Definitions are keyed by file name, as upstream loads them; a
	// differing id is recorded but does not invalidate the file.
	r.Meta.ID = scalar(field(root, "id"))
	if r.Meta.ID != r.DefID {
		r.Warnings = append(r.Warnings, "id-mismatch")
	}
	for _, key := range []string{"name", "links", "caps", "search"} {
		if field(root, key) == nil {
			r.Errors = append(r.Errors, "missing-"+key)
		}
	}
	r.Meta = Meta{
		ID:   r.Meta.ID,
		Name: scalar(field(root, "name")), Type: scalar(field(root, "type")), Language: scalar(field(root, "language")),
		Links: scalars(field(root, "links")), LegacyLinks: scalars(field(root, "legacylinks")),
		Replaces: scalars(field(root, "replaces")),
	}
	if delay := field(root, "requestDelay"); delay != nil {
		var v float64
		if delay.Decode(&v) != nil || v < 0 {
			r.Errors = append(r.Errors, "request-delay")
		}
		r.Meta.RequestDelay = v
	}
	if len(r.Meta.Links) == 0 && field(root, "links") != nil {
		r.Errors = append(r.Errors, "links")
	}
	templates, regexes := 0, 0
	walk(root, func(n *yaml.Node) {
		switch n.Kind {
		case yaml.ScalarNode:
			if n.ShortTag() == "!!str" && (strings.Contains(n.Value, "{{") || strings.Contains(n.Value, "}}")) {
				if _, err := cardigann.Compile(n.Value); err != nil {
					templates++
				}
			}
		case yaml.MappingNode:
			switch scalar(field(n, "name")) {
			case "regexp", "re_replace":
				if pattern, ok := filterPattern(field(n, "args")); ok {
					if _, err := dotnetregex.Compile(pattern); err != nil {
						regexes++
					}
				}
			}
		}
	})
	if templates > 0 {
		r.Errors = append(r.Errors, "template")
	}
	if regexes > 0 {
		r.Errors = append(r.Errors, "regex")
	}
	r.Valid = len(r.Errors) == 0
	return r
}

func filterPattern(args *yaml.Node) (string, bool) {
	if args == nil {
		return "", false
	}
	if args.Kind == yaml.SequenceNode && len(args.Content) > 0 {
		args = args.Content[0]
	}
	if args.Kind != yaml.ScalarNode {
		return "", false
	}
	return args.Value, true
}

func walk(n *yaml.Node, visit func(*yaml.Node)) {
	stack := []*yaml.Node{n}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		visit(n)
		stack = append(stack, n.Content...)
	}
}

func field(n *yaml.Node, name string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == name {
			return n.Content[i+1]
		}
	}
	return nil
}

func scalar(n *yaml.Node) string {
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

func scalars(n *yaml.Node) []string {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.ScalarNode {
		return []string{n.Value}
	}
	var out []string
	for _, c := range n.Content {
		if c.Kind == yaml.ScalarNode && c.Value != "" {
			out = append(out, c.Value)
		}
	}
	return out
}

// Report summarises one definition set (ACQ-046). Only files with errors or
// warnings are listed.
type Report struct {
	Definitions int      `json:"definitions"`
	Valid       int      `json:"valid"`
	Issues      []Result `json:"issues,omitempty"`
}

// Add records one validation result.
func (r *Report) Add(result Result) {
	r.Definitions++
	if result.Valid {
		r.Valid++
	}
	if !result.Valid || len(result.Warnings) > 0 {
		result.Meta = Meta{}
		r.Issues = append(r.Issues, result)
	}
}
