package engine

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

// JSON selectors follow the observable behaviour of Prowlarr v3.1.0.5799,
// which reads a selector as a Newtonsoft.Json path followed by optional
// pseudo selectors:
//
//	path[:has(arg)|:not(arg)|:contains(text)]...
//
// The path ends at the first ':'. An argument ends at the first ')' that is
// followed by ':' or the end of the selector. A :has or :not argument is a
// path, or a path with its own pseudo selectors; a :contains argument is
// literal text, quotes included, compared ordinally with the selected value.
//
// The path subset is dotted keys, each with optional [N] indexes, and an
// optional leading $. Wildcards, recursive descent, quoted keys, slices and
// filter expressions are not supported.

const (
	maxJSONSelectorBytes = 4 << 10
	maxJSONPseudos       = 16
	maxJSONPseudoDepth   = 4
)

// jsonPseudo is one :has, :not or :contains selector.
type jsonPseudo struct {
	name string
	text string // contains
	// has and not: the argument's path and its own pseudo selectors.
	path    []string
	pseudos []jsonPseudo
}

var jsonIndexedKey = regexp.MustCompile(`^([^\[\]():*{} \t\r\n]*)((?:\[[0-9]{1,9}\])*)$`)

// compileSelector compiles a JSON path. Index steps keep their brackets,
// which keys cannot contain. An empty selector is a nil path and $ alone is
// an empty one; both select the whole token.
func compileSelector(selector string) ([]string, bool) {
	if selector == "" {
		return nil, true // Top-level array for rows.
	}
	if len(selector) > maxJSONSelectorBytes || strings.IndexByte(selector, selectorMarker) >= 0 {
		return nil, false
	}
	if selector == "$" {
		return []string{}, true
	}
	rooted := false
	if rest, ok := strings.CutPrefix(selector, "$."); ok {
		selector = rest
	} else if strings.HasPrefix(selector, "$[") {
		selector, rooted = selector[1:], true
	}
	var path []string
	for i, segment := range strings.Split(selector, ".") {
		m := jsonIndexedKey.FindStringSubmatch(segment)
		// Only a leading index may stand without a key.
		if m == nil || m[1] == "" && (m[2] == "" || i > 0) || rooted && i == 0 && m[1] != "" {
			return nil, false
		}
		if m[1] != "" {
			path = append(path, m[1])
		}
		for indexes := m[2]; indexes != ""; {
			end := strings.IndexByte(indexes, ']')
			path = append(path, indexes[:end+1])
			indexes = indexes[end+1:]
		}
	}
	return path, true
}

// compileJSONSelector splits a selector into its path and pseudo selectors.
// The path is nil when the selector has none.
func compileJSONSelector(selector string, depth int) ([]string, []jsonPseudo, bool) {
	var bindings selectorBindings
	if strings.IndexByte(selector, selectorMarker) >= 0 {
		return nil, nil, false
	}
	return parseJSONSelector(selector, depth, &bindings)
}

func parseJSONSelector(selector string, depth int, bindings *selectorBindings) ([]string, []jsonPseudo, bool) {
	if len(selector) > maxJSONSelectorBytes || depth > maxJSONPseudoDepth {
		return nil, nil, false
	}
	base, rest := selector, ""
	if i := strings.IndexByte(selector, ':'); i >= 0 {
		base, rest = selector[:i], selector[i:]
	}
	path, ok := compileSelector(base)
	if !ok {
		return nil, nil, false
	}
	var pseudos []jsonPseudo
	for rest != "" {
		name, after, open := strings.Cut(strings.TrimPrefix(rest, ":"), "(")
		if rest[0] != ':' || !open || len(pseudos) == maxJSONPseudos {
			return nil, nil, false
		}
		end := -1
		for i := 1; i < len(after); i++ {
			if after[i] == ')' && (i+1 == len(after) || after[i+1] == ':') {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, nil, false
		}
		p, arg := jsonPseudo{name: name}, after[:end]
		rest = after[end+1:]
		switch name {
		case "contains":
			p.text = bindings.expand(arg)
			if p.text == "" {
				return nil, nil, false
			}
		case "has", "not":
			if p.path, p.pseudos, ok = parseJSONSelector(arg, depth+1, bindings); !ok || p.path == nil && p.pseudos == nil {
				return nil, nil, false
			}
		default:
			return nil, nil, false
		}
		pseudos = append(pseudos, p)
	}
	return path, pseudos, true
}

// jsonSelection holds either a compiled static path or a template. Only
// :contains arguments can accept literal bindings in the JSON grammar.
type jsonSelection struct {
	path    []string
	pseudos []jsonPseudo
	tmpl    *cardigann.Template
}

func compileJSONSelection(source string, field bool) (jsonSelection, string) {
	tmpl, kind := compileSelectorTemplate(source)
	if kind != "" {
		return jsonSelection{}, kind
	}
	if tmpl != nil {
		return jsonSelection{tmpl: tmpl}, ""
	}
	path, pseudos, ok := compileJSONSelector(source, 0)
	if !ok || field && path == nil && pseudos == nil {
		if field {
			return jsonSelection{}, "unsupported-field"
		}
		return jsonSelection{}, "unsupported-rows"
	}
	if field && path == nil {
		path = []string{}
	}
	return jsonSelection{path: path, pseudos: pseudos}, ""
}

// compileJSONFieldSelection keeps the leading-dot convention separate from
// rendering. Only a literal .. prefix selects the original array element.
func compileJSONFieldSelection(source string) (jsonSelection, bool, string) {
	selection, kind := compileJSONSelection(strings.TrimLeft(source, "."), true)
	return selection, strings.HasPrefix(source, ".."), kind
}

func (s jsonSelection) resolve(values cardigann.SearchValues, field bool, deadline time.Time) ([]string, []jsonPseudo, string) {
	if s.tmpl == nil {
		return s.path, s.pseudos, ""
	}
	syntax, bindings, kind := renderSelector(s.tmpl, values, maxJSONSelectorBytes, deadline)
	if kind != "" {
		return nil, nil, kind
	}
	path, pseudos, ok := parseJSONSelector(syntax, 0, &bindings)
	if !ok || len(bindings) != 0 || field && path == nil && pseudos == nil {
		return nil, nil, "invalid-rendered-selector"
	}
	return path, pseudos, ""
}

func selectJSON(node any, path []string) any {
	node, _ = lookupJSON(node, path)
	return node
}

// lookupJSON follows a path through JSON objects and arrays. found is false
// for a missing key, an index out of range or a step into the wrong type,
// where Newtonsoft's SelectToken returns null; a JSON null value is found.
func lookupJSON(node any, path []string) (any, bool) {
	for _, key := range path {
		if strings.HasPrefix(key, "[") {
			list, ok := node.([]any)
			i, err := strconv.Atoi(strings.Trim(key, "[]"))
			if !ok || err != nil || i >= len(list) {
				return nil, false
			}
			node = list[i]
			continue
		}
		object, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		if node, ok = object[key]; !ok {
			return nil, false
		}
	}
	return node, true
}

// matchJSONPseudos reports whether node passes every pseudo selector. kind is
// a fixed failure code when :contains reads a value whose .NET text this
// subset does not reproduce.
func matchJSONPseudos(node any, pseudos []jsonPseudo) (bool, string) {
	for _, p := range pseudos {
		if p.name == "contains" {
			text, ok := jsonTokenText(node)
			if !ok {
				return false, "unsupported-json-selector"
			}
			if !strings.Contains(text, p.text) {
				return false, ""
			}
			continue
		}
		target, found := lookupJSON(node, p.path)
		if found {
			var kind string
			if found, kind = matchJSONPseudos(target, p.pseudos); kind != "" {
				return false, kind
			}
		}
		if found != (p.name == "has") {
			return false, ""
		}
	}
	return true, ""
}

// jsonTokenText is Newtonsoft's JToken.ToString() for a scalar, with the
// invariant culture. Objects, arrays, date-like strings and numbers outside
// double range are not reproduced.
func jsonTokenText(value any) (string, bool) {
	switch v := value.(type) {
	case nil:
		return "", true
	case string:
		return v, !jsonDateLike(v)
	case json.Number:
		s := v.String()
		if !strings.ContainsAny(s, ".eE") {
			if s == "-0" {
				return "0", true
			}
			return s, true
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsInf(f, 0) {
			return "", false
		}
		if math.Signbit(f) {
			return "-" + formatDotNetDouble(-f), true
		}
		return formatDotNetDouble(f), true
	}
	return scalarText(value)
}

// rowsSelectorSupported also smoke-tests the unset and set branches of a
// templated JSON rows selector in the offline static inventory.
func rowsSelectorSupported(source string, selector jsonSelection) bool {
	if selector.tmpl == nil {
		return true
	}
	config := map[string]string{}
	for _, ref := range contextReference.FindAllStringSubmatch(source, -1) {
		if ref[1] == "Config" {
			config[ref[2]] = "x"
		}
	}
	for _, values := range []cardigann.SearchValues{{}, {Config: config}} {
		if _, _, kind := selector.resolve(values, false, time.Time{}); kind != "" {
			return false
		}
	}
	return true
}
