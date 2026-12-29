package engine

import (
	"bytes"
	"cmp"
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.yaml.in/yaml/v4"
)

const (
	maxValidationIssues = 16
	maxDefinitionNodes  = 8192
	maxDefinitionDepth  = 48
)

type definitionSchema struct {
	schema *jsonschema.Schema
}

type validationResult struct {
	Errors, Warnings int
	Issues           []validationIssue `json:",omitempty"`
}

type validationIssue struct {
	Line, Column int
	Kind         string
	Warning      bool `json:",omitempty"`
}

// The only resource available to the compiler is the schema from the verified
// tree. The library supplies its built-in metaschemas.
type offlineSchemaLoader struct{}

func (offlineSchemaLoader) Load(string) (any, error) {
	return nil, errors.New("external schema resources are disabled")
}

func compileDefinitionSchema(data []byte) (*definitionSchema, error) {
	if data == nil {
		return nil, errors.New("verified tree is missing schema.json")
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("invalid schema.json in verified tree")
	}
	const url = "https://cardigann.invalid/v11/schema.json"
	compiler := jsonschema.NewCompiler()
	compiler.UseLoader(offlineSchemaLoader{})
	compiler.AssertFormat()
	if err := compiler.AddResource(url, value); err != nil {
		return nil, errors.New("could not register verified schema.json")
	}
	schema, err := compiler.Compile(url)
	if err != nil {
		return nil, errors.New("could not compile verified schema.json")
	}
	return &definitionSchema{schema}, nil
}

func (s *definitionSchema) validate(root *yaml.Node) (*validationResult, error) {
	r := &validationResult{}
	p := yamlProjection{members: make(map[*yaml.Node]map[string]*yaml.Node)}
	value, issue := p.convert(root, 0)
	if issue != nil {
		return nil, issue
	}
	if err := s.schema.Validate(value); err != nil {
		var validationErr *jsonschema.ValidationError
		if errors.As(err, &validationErr) {
			p.report(r, root, validationErr)
		} else {
			r.add(root, "invalid", false)
		}
	}
	return r, nil
}

// yamlProjection preserves scalar types and indexes object members for mapping
// JSON Schema errors back to source locations without printing input text.
type yamlProjection struct {
	nodes   int
	members map[*yaml.Node]map[string]*yaml.Node
}

func (p *yamlProjection) convert(node *yaml.Node, depth int) (any, *yamlProjectionError) {
	p.nodes++
	if p.nodes > maxDefinitionNodes || depth > maxDefinitionDepth {
		return nil, yamlIssue(node, "limit")
	}
	switch node.Kind {
	case yaml.MappingNode:
		if node.ShortTag() != "!!map" {
			return nil, yamlIssue(node, "unsupported-value")
		}
		object := make(map[string]any)
		fields := make(map[string]*yaml.Node)
		p.members[node] = fields
		for i := 0; i < len(node.Content); i += 2 {
			key, child := node.Content[i], node.Content[i+1]
			// Keep the spelling of scalar keys such as numeric category IDs
			// and boolean-looking selector case labels.
			if key.Kind != yaml.ScalarNode || !supportedKeyTag(key.ShortTag()) {
				return nil, yamlIssue(key, "unsupported-key")
			}
			if _, exists := fields[key.Value]; exists {
				return nil, yamlIssue(key, "duplicate-key")
			}
			fields[key.Value] = child
			value, issue := p.convert(child, depth+1)
			if issue != nil {
				return nil, issue
			}
			object[key.Value] = value
		}
		return object, nil
	case yaml.SequenceNode:
		if node.ShortTag() != "!!seq" {
			return nil, yamlIssue(node, "unsupported-value")
		}
		array := make([]any, 0, len(node.Content))
		for _, child := range node.Content {
			value, issue := p.convert(child, depth+1)
			if issue != nil {
				return nil, issue
			}
			array = append(array, value)
		}
		return array, nil
	case yaml.ScalarNode:
		switch node.ShortTag() {
		case "!!str", "!!timestamp":
			return node.Value, nil
		case "!!null", "!!bool", "!!int", "!!float":
			var value any
			if err := node.Decode(&value); err == nil {
				if n, ok := value.(float64); !ok || (!math.IsNaN(n) && !math.IsInf(n, 0)) {
					return value, nil
				}
			}
		}
	case yaml.AliasNode:
		return nil, yamlIssue(node, "alias")
	}
	return nil, yamlIssue(node, "unsupported-value")
}

func supportedKeyTag(tag string) bool {
	switch tag {
	case "!!str", "!!int", "!!float", "!!bool", "!!null", "!!timestamp":
		return true
	default:
		return false
	}
}

type yamlProjectionError struct {
	Line, Column int
	Kind         string
}

func (*yamlProjectionError) Error() string { return errDocument.Error() }
func (*yamlProjectionError) Unwrap() error { return errDocument }

func yamlIssue(node *yaml.Node, code string) *yamlProjectionError {
	return &yamlProjectionError{node.Line, node.Column, code}
}

func (p *yamlProjection) locate(node *yaml.Node, path []string) *yaml.Node {
	for _, segment := range path {
		var child *yaml.Node
		switch node.Kind {
		case yaml.MappingNode:
			child = p.members[node][segment]
		case yaml.SequenceNode:
			if i, err := strconv.Atoi(segment); err == nil && i >= 0 && i < len(node.Content) {
				child = node.Content[i]
			}
		}
		if child == nil {
			break
		}
		node = child
	}
	return node
}

func (p *yamlProjection) report(r *validationResult, root *yaml.Node, err *jsonschema.ValidationError) {
	if extra, ok := err.ErrorKind.(*kind.AdditionalProperties); ok {
		node := p.locate(root, err.InstanceLocation)
		for _, name := range extra.Properties {
			r.add(p.locate(node, []string{name}), "unknown-key", true)
		}
		return
	}
	switch err.ErrorKind.(type) {
	case *kind.Schema, *kind.Group, *kind.Reference, *kind.AllOf:
		if len(err.Causes) > 0 {
			for _, cause := range err.Causes {
				p.report(r, root, cause)
			}
			return
		}
	}
	// Keep combinator failures at the enclosing value. Their causes can
	// contain failures from mutually exclusive alternatives.
	code := "invalid"
	if path := err.ErrorKind.KeywordPath(); len(path) > 0 {
		code = path[0]
	}
	r.add(p.locate(root, err.InstanceLocation), code, false)
}

func (r *validationResult) add(node *yaml.Node, code string, warning bool) {
	if warning {
		r.Warnings++
	} else {
		r.Errors++
	}
	issue := validationIssue{node.Line, node.Column, code, warning}
	i, _ := slices.BinarySearchFunc(r.Issues, issue, compareIssues)
	if i < maxValidationIssues {
		if len(r.Issues) == maxValidationIssues {
			r.Issues = r.Issues[:maxValidationIssues-1]
		}
		r.Issues = slices.Insert(r.Issues, i, issue)
	}
}

func compareIssues(a, b validationIssue) int {
	if a.Warning != b.Warning {
		if a.Warning {
			return 1
		}
		return -1
	}
	return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.Column, b.Column), cmp.Compare(a.Kind, b.Kind))
}
