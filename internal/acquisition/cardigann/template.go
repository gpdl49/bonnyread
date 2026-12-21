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
	MaxSourceBytes         = 8 * 1024
	MaxActions             = 128
	MaxNesting             = 8
	MaxEvaluatedConditions = 32
	MaxCategories          = 256
	MaxOutputBytes         = 32 * 1024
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
	branch
	jump
)

type part struct {
	op        operation
	text      string
	target    int // next part after a skipped branch
	predicate condition
}

var (
	queryAction = regexp.MustCompile(`^\.Query\.(` + queryNamePattern + `)$`)
	joinAction  = regexp.MustCompile(`^join[ \t]+\.Categories[ \t]+"([^"\\{}\r\n]*)"$`)
)

// Compile accepts literal text, {{.Keywords}}, {{.Query.Name}}, and
// {{join .Categories "separator"}}. Spaces and tabs may surround an action.
// A separator may be empty but cannot contain quotes, backslashes, braces or newlines.
// Blocks use {{if condition}}...{{else}}...{{end}} with an optional else.
// Conditions test a scalar for nonempty text or compare it with a quoted string
// using eq or ne (case-sensitive, same quoting rules as join). Only the selected branch consumes render budgets.
// Doubled braces are reserved delimiters. Unsupported actions fail validation.
func Compile(source string) (Template, error) {
	if len(source) > MaxSourceBytes {
		return Template{}, ErrLimit
	}
	var t Template
	actions := 0
	var blocks []int // most recent if or else instruction for each open block
	for source != "" {
		before, rest, open := strings.Cut(source, "{{")
		if strings.Contains(before, "}}") {
			return Template{}, ErrSyntax
		}
		if before != "" {
			t.parts = append(t.parts, part{op: literal, text: before})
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
		source = after
		body = strings.Trim(body, " \t")
		var p part
		switch {
		case body == "else":
			if len(blocks) == 0 {
				return Template{}, ErrSyntax
			}
			last := len(blocks) - 1
			open := blocks[last]
			if t.parts[open].op != branch {
				return Template{}, ErrSyntax
			}
			t.parts[open].target = len(t.parts) + 1
			blocks[last] = len(t.parts)
			p.op = jump
		case body == "end":
			if len(blocks) == 0 {
				return Template{}, ErrSyntax
			}
			last := len(blocks) - 1
			t.parts[blocks[last]].target = len(t.parts)
			blocks = blocks[:last]
			continue
		case strings.HasPrefix(body, "if ") || strings.HasPrefix(body, "if\t"):
			if len(blocks) >= MaxNesting {
				return Template{}, ErrLimit
			}
			c, err := parseCondition(strings.TrimLeft(body[2:], " \t"))
			if err != nil {
				return Template{}, err
			}
			blocks = append(blocks, len(t.parts))
			p = part{op: branch, predicate: c}
		case body == ".Keywords":
			p.op = keywords
		default:
			if m := queryAction.FindStringSubmatch(body); m != nil {
				p = part{op: query, text: m[1]}
			} else if m := joinAction.FindStringSubmatch(body); m != nil {
				p = part{op: joinCategories, text: m[1]}
			} else {
				return Template{}, ErrAction
			}
		}
		t.parts = append(t.parts, p)
	}
	if len(blocks) != 0 {
		return Template{}, ErrSyntax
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
	evaluated := 0
	for pc := 0; pc < len(t.parts); {
		p := t.parts[pc]
		pc++
		s := p.text
		switch p.op {
		case branch:
			evaluated++
			if evaluated > MaxEvaluatedConditions {
				return "", ErrLimit
			}
			if !p.predicate.matches(v) {
				pc = p.target
			}
			continue
		case jump:
			pc = p.target
			continue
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
