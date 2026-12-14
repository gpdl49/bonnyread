package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"regexp"
	"strconv"
	"time"

	"github.com/dlclark/regexp2"
)

const acquisitionSource = "../../acquisition/acquisition.go"

type patternSpec struct {
	id, expression string
	ignoreCase     bool
	hybrid         bool
	features       []string
}

type patternCoverage struct {
	ID              string   `json:"id"`
	RE2Compiles     bool     `json:"re2_compiles"`
	Regexp2Features []string `json:"regexp2_features,omitempty"`
}

type cascade struct {
	patterns map[string]*regexp2.Regexp
	coverage []patternCoverage
	hybrid   []patternCoverage
}

// Acquisition's rules are package-private. Read the literal declarations at
// evaluator startup so both candidates use the same patterns as the runtime.
func acquisitionPatterns(source []byte) ([]patternSpec, error) {
	file, err := parser.ParseFile(gotoken.NewFileSet(), "acquisition.go", source, 0)
	if err != nil {
		return nil, err
	}
	features := map[string][]string{
		"structure":   {"negative lookahead"},
		"resolutions": {"negative lookbehind", "negative lookahead"},
		"webdl":       nil,
		"h264":        nil,
	}
	var rules []patternSpec
	for _, decl := range file.Decls {
		general, ok := decl.(*ast.GenDecl)
		if !ok || general.Tok != gotoken.VAR {
			continue
		}
		for _, spec := range general.Specs {
			value := spec.(*ast.ValueSpec)
			for index, name := range value.Names {
				needs, wanted := features[name.Name]
				if !wanted {
					continue
				}
				if index >= len(value.Values) {
					return nil, fmt.Errorf("acquisition.%s has no literal pattern call", name)
				}
				expression, err := acquisitionPattern(value.Values[index])
				if err != nil {
					return nil, fmt.Errorf("acquisition.%s: %w", name, err)
				}
				rules = append(rules, patternSpec{
					id: "acquisition." + name.Name, expression: expression, ignoreCase: true,
					hybrid: name.Name == "structure", features: needs,
				})
				delete(features, name.Name)
			}
		}
	}
	if len(features) > 0 {
		return nil, fmt.Errorf("missing acquisition pattern declarations: %v", features)
	}
	return rules, nil
}

func acquisitionPattern(expr ast.Expr) (string, error) {
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
		name, direct := call.Fun.(*ast.Ident)
		arg, literal := call.Args[0].(*ast.BasicLit)
		if direct && name.Name == "pattern" && literal && arg.Kind == gotoken.STRING {
			return strconv.Unquote(arg.Value)
		}
	}
	return "", fmt.Errorf("expected pattern called with a string literal")
}

func newCascade(source []byte) (cascade, error) {
	runtimeRules, err := acquisitionPatterns(source)
	if err != nil {
		return cascade{}, err
	}
	c := cascade{patterns: make(map[string]*regexp2.Regexp)}
	for _, spec := range append(runtimeRules, evalPatterns...) {
		if _, duplicate := c.patterns[spec.id]; duplicate {
			return cascade{}, fmt.Errorf("duplicate rule ID %s", spec.id)
		}
		var options regexp2.RegexOptions
		re2 := spec.expression
		if spec.ignoreCase {
			options = regexp2.IgnoreCase
			re2 = "(?i)" + re2
		}
		pattern, err := regexp2.Compile(spec.expression, options)
		if err != nil {
			return cascade{}, fmt.Errorf("compile %s: %w", spec.id, err)
		}
		pattern.MatchTimeout = 250 * time.Millisecond
		c.patterns[spec.id] = pattern
		_, re2Err := regexp.Compile(re2)
		coverage := patternCoverage{spec.id, re2Err == nil, spec.features}
		if coverage.RE2Compiles != (len(spec.features) == 0) {
			return cascade{}, fmt.Errorf("RE2 feature inventory disagrees with compile result for %s: %v", spec.id, re2Err)
		}
		c.coverage = append(c.coverage, coverage)
		if spec.hybrid {
			c.hybrid = append(c.hybrid, coverage)
		}
	}
	return c, nil
}

// Keep one error per parse. No further rules run after a failed match.
type cascadeMatch struct {
	patterns map[string]*regexp2.Regexp
	err      error
}

func (m *cascadeMatch) find(id, title string) *regexp2.Match {
	if m.err != nil {
		return nil
	}
	match, err := m.patterns[id].FindStringMatch(title)
	if err != nil {
		m.err = fmt.Errorf("%s: %w", id, err)
	}
	return match
}

func (m *cascadeMatch) all(id, title string) []*regexp2.Match {
	var matches []*regexp2.Match
	for match := m.find(id, title); match != nil; {
		matches = append(matches, match)
		next, err := m.patterns[id].FindNextMatch(match)
		if err != nil {
			m.err = fmt.Errorf("%s: %w", id, err)
			break
		}
		match = next
	}
	return matches
}

func capture(match *regexp2.Match, name string) string {
	if match != nil {
		if group := match.GroupByName(name); group != nil {
			return group.String()
		}
	}
	return ""
}
