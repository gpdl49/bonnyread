package main

import (
	"encoding/json"
	"strings"
)

// This file implements the JSON selector subset. A selector is a dotted path
// with optional array indexes (files[0].name), followed by the Cardigann
// pseudo-selectors :has(x), :not(x) and :contains(text):
//
//   - has and not test whether the path x, relative to the selection, is
//     present (a JSON null is present); x may carry pseudo-selectors itself
//   - contains is an ordinal test on the text of the selection, taken
//     verbatim, quotes included
//
// Cardigann applies them to the elements of the rows array and to the
// selection of a field.

const (
	maxJSONIndexDigits = 6
	maxJSONFilters     = 16
	maxJSONFilterDepth = 4
)

type jsonPredicate struct {
	path    []string // keys and [N] indexes; empty selects the node itself
	filters []jsonFilter
}

type jsonFilter struct {
	kind  string        // has, not or contains
	inner jsonPredicate // has and not
	text  string        // contains
}

// compileSelector compiles a path. An index segment is spelled [N], which no
// object key can be.
func compileSelector(selector string) ([]string, bool) {
	if selector == "" {
		return nil, true // Top-level array for rows.
	}
	if len(selector) > maxSelectorBytes || strings.ContainsAny(selector, "():*{} \t\r\n") {
		return nil, false
	}
	var path []string
	for _, part := range strings.Split(selector, ".") {
		key, indexes, indexed := strings.Cut(part, "[")
		if key == "" || strings.Contains(key, "]") {
			return nil, false
		}
		path = append(path, key)
		for indexed {
			var index string
			var closed bool
			index, indexes, closed = strings.Cut(indexes, "]")
			if !closed || index == "" || len(index) > maxJSONIndexDigits || strings.Trim(index, "0123456789") != "" {
				return nil, false
			}
			path = append(path, "["+index+"]")
			if indexes == "" {
				break
			}
			if indexes, indexed = strings.CutPrefix(indexes, "["); !indexed {
				return nil, false
			}
		}
	}
	return path, true
}

func parseJSONSelector(selector string) (jsonPredicate, bool) {
	if len(selector) > maxSelectorBytes {
		return jsonPredicate{}, false
	}
	return parseJSONPredicate(selector, 0)
}

func parseJSONPredicate(s string, depth int) (jsonPredicate, bool) {
	var p jsonPredicate
	end := strings.IndexByte(s, ':')
	if end < 0 {
		end = len(s)
	}
	var ok bool
	if p.path, ok = compileSelector(s[:end]); !ok || depth > maxJSONFilterDepth {
		return p, false
	}
	for rest := s[end:]; rest != ""; {
		name, after, open := strings.Cut(strings.TrimPrefix(rest, ":"), "(")
		closing := closingParen(after)
		if !strings.HasPrefix(rest, ":") || !open || closing < 0 || len(p.filters) == maxJSONFilters {
			return p, false
		}
		key := after[:closing]
		rest = after[closing+1:]
		// Cardigann ends an argument at the first ")" before a ":".
		if key == "" || strings.Contains(key, "):") {
			return p, false
		}
		f := jsonFilter{kind: name}
		switch name {
		case "contains":
			f.text = key
		case "has", "not":
			if f.inner, ok = parseJSONPredicate(key, depth+1); !ok {
				return p, false
			}
		default:
			return p, false
		}
		p.filters = append(p.filters, f)
	}
	return p, true
}

// closingParen returns the index of the parenthesis that closes s, or -1.
func closingParen(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// matchJSONFilters reports whether node passes every pseudo-selector. kind is
// a fixed failure code for a value whose text this subset cannot reproduce.
func matchJSONFilters(node any, filters []jsonFilter) (bool, string) {
	for _, f := range filters {
		var ok bool
		var kind string
		if f.kind == "contains" {
			var text string
			if text, kind = containsText(node); kind == "" {
				ok = strings.Contains(text, f.text)
			}
		} else {
			inner, found := lookupJSON(node, f.inner.path)
			if found {
				ok, kind = matchJSONFilters(inner, f.inner.filters)
			}
			if f.kind == "not" {
				ok = !ok
			}
		}
		if !ok || kind != "" {
			return false, kind
		}
	}
	return true, ""
}

// containsText is JToken.ToString() for the values that convert the same in
// every culture, taken as invariant for numbers. Objects and arrays print as
// indented JSON, and date-like strings are parsed as dates; neither is
// reproduced here.
func containsText(node any) (string, string) {
	const unsupported = "unsupported-json-contains"
	switch v := node.(type) {
	case nil:
		return "", ""
	case string:
		if jsonDateLike(v) || len(v) > maxFilterValueBytes {
			return "", unsupported
		}
	case json.Number:
		// Newtonsoft reads a number with a fraction or exponent as a double.
		if strings.ContainsAny(v.String(), ".eE") {
			f, err := v.Float64()
			if err != nil {
				return "", unsupported
			}
			return formatDotNetDouble(f), ""
		}
		if _, err := v.Int64(); err != nil {
			return "", unsupported
		}
	}
	text, ok := scalarText(node)
	if !ok {
		return "", unsupported
	}
	return text, ""
}
