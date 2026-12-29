// Package cardigann renders a bounded subset of Cardigann templates.
// Compile once during definition validation, then render with each search's values.
package cardigann

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// Limits are inclusive. Byte limits apply to raw strings before any URL encoding.
const (
	MaxSourceBytes         = 8 * 1024
	MaxActions             = 128
	MaxNesting             = 8
	MaxEvaluatedConditions = 32
	MaxCategories          = 256
	MaxOutputBytes         = 32 * 1024
	maxRenderSteps         = MaxActions * MaxCategories
)

var (
	ErrSyntax      = errors.New("cardigann: malformed template delimiters")
	ErrAction      = errors.New("cardigann: unsupported template action")
	ErrLimit       = errors.New("cardigann: template limit exceeded")
	ErrRegex       = errors.New("cardigann: invalid regex replacement")
	ErrDownloadURI = errors.New("cardigann: invalid download URI")
)

// SearchValues contains raw text. Map keys omit the namespace prefix.
// Use "True" and the empty string for checkboxes. Today is caller-supplied.
// Absent scalar fields render empty. Categories retain order and duplicates.
type SearchValues struct {
	Keywords   string
	Query      map[string]string
	Config     map[string]string
	Result     map[string]string
	Today      time.Time
	Categories []string
	// DownloadURI is the optional absolute HTTP(S) URL for download templates.
	DownloadURI string
}

// Template is an immutable compiled search input. Its zero value renders empty.
type Template struct{ parts []part }

type operation uint8

const (
	literal operation = iota
	substitute
	joinCategories
	branch
	jump
	beginRange
	endRange
)

type part struct {
	op     operation
	text   string
	target int // next part after a skipped branch
	expr   expression
}

var joinAction = regexp.MustCompile(`^join[ \t]+\.Categories[ \t]+"([^"\\{}\r\n]*)"$`)

// Compile validates all branches before rendering. The supported range form is
// range .Categories, with a scoped current element (.) and no else branch.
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
		fields := strings.Fields(body)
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
			open := blocks[last]
			if t.parts[open].op == beginRange {
				t.parts = append(t.parts, part{op: endRange, target: open + 1})
			}
			t.parts[open].target = len(t.parts)
			blocks = blocks[:last]
			continue
		case strings.HasPrefix(body, "if ") || strings.HasPrefix(body, "if\t"):
			if len(blocks) >= MaxNesting {
				return Template{}, ErrLimit
			}
			expr, err := parseExpression(body[2:])
			if err != nil {
				return Template{}, err
			}
			blocks = append(blocks, len(t.parts))
			p = part{op: branch, expr: expr}
		case len(fields) == 2 && fields[0] == "range" && fields[1] == ".Categories":
			if len(blocks) >= MaxNesting {
				return Template{}, ErrLimit
			}
			blocks = append(blocks, len(t.parts))
			p.op = beginRange
		default:
			if m := joinAction.FindStringSubmatch(body); m != nil {
				p = part{op: joinCategories, text: m[1]}
				break
			}
			expr, err := parseExpression(body)
			if err != nil {
				return Template{}, err
			}
			p = part{op: substitute, expr: expr}
		}
		t.parts = append(t.parts, p)
	}
	if len(blocks) != 0 {
		return Template{}, ErrSyntax
	}
	return t, nil
}

// Render substitutes values verbatim in a single pass. Errors return empty output.
func (t Template) Render(v SearchValues) (string, error) { return t.render(v, nil, 0, time.Time{}) }

// RenderEscaped is Render with escape applied to every substituted value,
// including the current range element and joined categories. Literal template
// text, string literals, the join separator and the inputs of re_replace are
// not escaped. A search path uses it so that a value cannot change the URL's
// structure.
func (t Template) RenderEscaped(v SearchValues, escape func(string) string) (string, error) {
	return t.render(v, escape, 0, time.Time{})
}

// RenderEscapedBounded also caps each input read by the template at
// MaxOutputBytes, including variables used only in conditions.
func (t Template) RenderEscapedBounded(v SearchValues, escape func(string) string, deadline time.Time) (string, error) {
	return t.render(v, escape, MaxOutputBytes, deadline)
}

func (t Template) render(v SearchValues, escape func(string) string, maxInputBytes int, deadline time.Time) (string, error) {
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return "", ErrLimit
	}
	values := evaluation{SearchValues: v, maxInputBytes: maxInputBytes, deadline: deadline}
	var out strings.Builder
	write := func(s string) bool {
		if len(s) > MaxOutputBytes-out.Len() {
			return false
		}
		out.WriteString(s)
		return true
	}
	evaluated := 0
	var loops []int
	current := ""
	for pc, steps := 0, 0; pc < len(t.parts); steps++ {
		if steps >= maxRenderSteps {
			return "", ErrLimit
		}
		p := t.parts[pc]
		pc++
		s := p.text
		switch p.op {
		case branch:
			evaluated++
			if evaluated > MaxEvaluatedConditions {
				return "", ErrLimit
			}
			value := p.expr.evaluate(&values, current)
			if values.err != nil {
				return "", values.err
			}
			if value == "" {
				pc = p.target
			}
			continue
		case jump:
			pc = p.target
			continue
		case beginRange:
			if len(v.Categories) > MaxCategories {
				return "", ErrLimit
			}
			if len(v.Categories) == 0 {
				pc = p.target
			} else {
				loops = append(loops, 0)
				current = v.Categories[0]
			}
			continue
		case endRange:
			last := len(loops) - 1
			loops[last]++
			if loops[last] < len(v.Categories) {
				pc = p.target
				current = v.Categories[loops[last]]
			} else {
				loops = loops[:last]
				if len(loops) > 0 {
					current = v.Categories[loops[last-1]]
				} else {
					current = ""
				}
			}
			continue
		case substitute:
			s = p.expr.evaluate(&values, current)
			if values.err != nil {
				return "", values.err
			}
			if escape != nil && p.expr.token != "" {
				s = escape(s)
			}
		case joinCategories:
			if len(v.Categories) > MaxCategories {
				return "", ErrLimit
			}
			for i, category := range v.Categories {
				if i > 0 && !write(p.text) {
					return "", ErrLimit
				}
				if maxInputBytes > 0 && len(category) > maxInputBytes {
					return "", ErrLimit
				}
				if escape != nil {
					category = escape(category)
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
