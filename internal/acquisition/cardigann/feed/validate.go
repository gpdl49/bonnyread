package feed

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/dotnetregex"
)

// Fixed validation codes. Reports never contain definition text (ACQ-046
// stores per-file errors in the set report).
const (
	CodeYAML     = "yaml"
	CodeTemplate = "template-compile"
	CodeRegex    = "regex-compile"
	CodeSchema   = "schema-version"
)

const maxIssues = 16

// Meta is the definition metadata stored beside each body.
type Meta struct {
	Name         string   `json:"name,omitempty"`
	Type         string   `json:"type,omitempty"`
	Language     string   `json:"language,omitempty"`
	Links        []string `json:"links,omitempty"`
	LegacyLinks  []string `json:"legacylinks,omitempty"`
	RequestDelay float64  `json:"requestDelay,omitempty"`
}

// Issue is one validation failure, located in the source.
type Issue struct {
	Code   string `json:"code"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"`
}

// Definition is one validated feed file.
type Definition struct {
	ID     string  `json:"id"`
	SHA256 string  `json:"sha256"`
	Valid  bool    `json:"valid"`
	Meta   Meta    `json:"meta"`
	Issues []Issue `json:"issues,omitempty"`
	// Errors counts every issue, including ones beyond the detail limit.
	Errors int    `json:"errors,omitempty"`
	Body   []byte `json:"-"`
}

// Definitions returns the YAML definitions of a fetched feed, validated.
// Non-YAML files (such as schema.json) are skipped.
func Definitions(files []File, schemaVersion int) []Definition {
	var out []Definition
	for _, f := range files {
		id, ok := strings.CutSuffix(f.Name, ".yml")
		if !ok {
			continue
		}
		out = append(out, Validate(id, f.Data, schemaVersion))
	}
	return out
}

// Validate checks one definition: the schema-version gate, a strict YAML
// parse, every template and every literal filter regex (ACQ-046,
// ACQ-047). Unknown keys are not errors.
func Validate(id string, body []byte, schemaVersion int) Definition {
	sum := sha256.Sum256(body)
	d := Definition{ID: id, SHA256: hex.EncodeToString(sum[:]), Body: body}
	if !supported(schemaVersion) {
		d.add(Issue{Code: CodeSchema})
		return d
	}
	var root yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(body))
	if err := dec.Decode(&root); err != nil || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
		d.add(Issue{Code: CodeYAML})
		return d
	}
	// The filename is the definition id, as in Prowlarr; a few v11 files
	// declare a different id: value.
	doc := root.Content[0]
	d.Meta = Meta{
		Name: text(scalar(doc, "name")), Type: text(scalar(doc, "type")), Language: text(scalar(doc, "language")),
		Links: list(value(doc, "links")), LegacyLinks: list(value(doc, "legacylinks")),
	}
	if delay := scalar(doc, "requestDelay"); delay != nil {
		var seconds float64
		if delay.Decode(&seconds) == nil && seconds > 0 {
			d.Meta.RequestDelay = seconds
		}
	}
	walk(doc, func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && (strings.Contains(n.Value, "{{") || strings.Contains(n.Value, "}}")) {
			if _, err := cardigann.Compile(n.Value); err != nil {
				d.add(at(CodeTemplate, n))
			}
		}
		if n.Kind == yaml.MappingNode {
			checkFilter(&d, n)
		}
	})
	d.Valid = d.Errors == 0
	return d
}

func supported(version int) bool {
	for _, v := range SupportedSchemaVersions {
		if v == version {
			return true
		}
	}
	return false
}

// checkFilter compiles the pattern of a literal regexp or re_replace filter.
// Templated patterns are compiled at render time.
func checkFilter(d *Definition, filter *yaml.Node) {
	name := text(scalar(filter, "name"))
	if name != "regexp" && name != "re_replace" {
		return
	}
	args := value(filter, "args")
	var pattern *yaml.Node
	switch {
	case args == nil:
	case args.Kind == yaml.ScalarNode:
		pattern = args
	case args.Kind == yaml.SequenceNode && len(args.Content) > 0:
		pattern = args.Content[0]
	}
	if pattern == nil || pattern.Kind != yaml.ScalarNode {
		d.add(at(CodeRegex, filter))
		return
	}
	if strings.Contains(pattern.Value, "{{") {
		return
	}
	if _, err := dotnetregex.CompileCaseSensitive(pattern.Value); err != nil {
		d.add(at(CodeRegex, pattern))
	}
}

func (d *Definition) add(issue Issue) {
	d.Errors++
	if len(d.Issues) < maxIssues {
		d.Issues = append(d.Issues, issue)
	}
}

func at(code string, n *yaml.Node) Issue {
	if n == nil {
		return Issue{Code: code}
	}
	return Issue{Code: code, Line: n.Line, Column: n.Column}
}

func walk(n *yaml.Node, visit func(*yaml.Node)) {
	visit(n)
	for _, c := range n.Content {
		walk(c, visit)
	}
}

func value(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func scalar(m *yaml.Node, key string) *yaml.Node {
	if v := value(m, key); v != nil && v.Kind == yaml.ScalarNode {
		return v
	}
	return nil
}

func text(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	return n.Value
}

func list(n *yaml.Node) []string {
	if n == nil || n.Kind != yaml.SequenceNode {
		return nil
	}
	var out []string
	for _, c := range n.Content {
		if c.Kind == yaml.ScalarNode {
			out = append(out, c.Value)
		}
	}
	return out
}

// Report summarises a staged set for the set row (ACQ-046). It names
// definition ids (filenames) and fixed issue codes only.
type Report struct {
	Definitions int `json:"definitions"`
	Valid       int `json:"valid"`
	Invalid     int `json:"invalid"`
	// Carried counts invalid files whose previous valid body stays in use.
	Carried int      `json:"carried"`
	Added   []string `json:"added,omitempty"`
	Changed []string `json:"changed,omitempty"`
	Removed []string `json:"removed,omitempty"`
	// Failures lists the invalid files with their located issues.
	Failures []Failure `json:"failures,omitempty"`
}

// Failure is one invalid file of a set.
type Failure struct {
	ID     string  `json:"id"`
	Errors int     `json:"errors"`
	Issues []Issue `json:"issues"`
}
