// Package cardigann renders a bounded subset of Cardigann search input templates.
// Compile once during definition validation, then render with each search's values.
package cardigann

import (
	"errors"
	"regexp"
	"strings"
)

// Limits are inclusive. Byte limits apply to raw strings before any URL encoding.
const (
	MaxSourceBytes = 8 * 1024
	MaxActions     = 128
	MaxCategories  = 256
	MaxOutputBytes = 32 * 1024
)

var (
	ErrSyntax = errors.New("cardigann: malformed template delimiters")
	ErrAction = errors.New("cardigann: unsupported template action")
	ErrLimit  = errors.New("cardigann: template limit exceeded")
)

// SearchValues contains raw text. Query keys omit the ".Query." prefix.
// Absent scalar fields render empty. Categories retain order and duplicates.
type SearchValues struct {
	Keywords   string
	Query      map[string]string
	Categories []string
}

// Template is an immutable compiled search input. Its zero value renders empty.
type Template struct{ parts []part }

type operation uint8

const (
	literal operation = iota
	keywords
	query
	joinCategories
)

type part struct {
	op   operation
	text string
}

var (
	queryAction = regexp.MustCompile(`^\.Query\.([A-Za-z_][A-Za-z0-9_]*)$`)
	joinAction  = regexp.MustCompile(`^join[ \t]+\.Categories[ \t]+"([^"\\{}\r\n]*)"$`)
)

// Compile accepts literal text, {{.Keywords}}, {{.Query.Name}}, and
// {{join .Categories "separator"}}. Spaces and tabs may surround an action.
// A separator may be empty but cannot contain quotes, backslashes, braces or newlines.
// Doubled braces are reserved delimiters. Unsupported actions fail validation.
func Compile(source string) (Template, error) {
	if len(source) > MaxSourceBytes {
		return Template{}, ErrLimit
	}
	var t Template
	actions := 0
	for source != "" {
		before, rest, open := strings.Cut(source, "{{")
		if strings.Contains(before, "}}") {
			return Template{}, ErrSyntax
		}
		if before != "" {
			t.parts = append(t.parts, part{literal, before})
		}
		if !open {
			break
		}
		body, after, closed := strings.Cut(rest, "}}")
		if !closed || strings.Contains(body, "{{") {
			return Template{}, ErrSyntax
		}
		actions++
		if actions > MaxActions {
			return Template{}, ErrLimit
		}
		body = strings.Trim(body, " \t")
		var p part
		if body == ".Keywords" {
			p.op = keywords
		} else if m := queryAction.FindStringSubmatch(body); m != nil {
			p = part{query, m[1]}
		} else if m := joinAction.FindStringSubmatch(body); m != nil {
			p = part{joinCategories, m[1]}
		} else {
			return Template{}, ErrAction
		}
		t.parts = append(t.parts, p)
		source = after
	}
	return t, nil
}

// Render substitutes values verbatim in a single pass. Errors return empty output.
func (t Template) Render(v SearchValues) (string, error) {
	var out strings.Builder
	write := func(s string) bool {
		if len(s) > MaxOutputBytes-out.Len() {
			return false
		}
		out.WriteString(s)
		return true
	}
	for _, p := range t.parts {
		s := p.text
		switch p.op {
		case keywords:
			s = v.Keywords
		case query:
			s = v.Query[p.text]
		case joinCategories:
			if len(v.Categories) > MaxCategories {
				return "", ErrLimit
			}
			for i, category := range v.Categories {
				if i > 0 && !write(p.text) {
					return "", ErrLimit
				}
				if !write(category) {
					return "", ErrLimit
				}
			}
			continue
		}
		if !write(s) {
			return "", ErrLimit
		}
	}
	return out.String(), nil
}
