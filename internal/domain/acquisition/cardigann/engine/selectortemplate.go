package engine

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

// Render selector syntax and selector data separately. Only the definition's
// own text (including conditional branches) reaches the selector grammar.
// The parser consumes each marker as literal data in a supported position.
const selectorMarker = byte(0)

func compileSelectorTemplate(source string) (*cardigann.Template, string) {
	if strings.IndexByte(source, selectorMarker) >= 0 {
		return nil, "unsupported-selector"
	}
	if !strings.Contains(source, "{{") {
		return nil, ""
	}
	tmpl, err := cardigann.Compile(source)
	if err != nil {
		return nil, "selector-template-" + templateError(err)
	}
	return &tmpl, ""
}

type selectorBindings []string

func (b *selectorBindings) next() string {
	value := (*b)[0]
	*b = (*b)[1:]
	return value
}

// expand is called on a leaf after the JSON parser has located its boundaries.
func (b *selectorBindings) expand(syntax string) string {
	literal, rest, found := strings.Cut(syntax, "\x00")
	if !found {
		return syntax
	}
	var value strings.Builder
	for found {
		value.WriteString(literal)
		value.WriteString(b.next())
		literal, rest, found = strings.Cut(rest, "\x00")
	}
	value.WriteString(literal)
	return value.String()
}

func renderSelector(t *cardigann.Template, values cardigann.SearchValues, limit int, deadline time.Time) (string, selectorBindings, string) {
	var bindings selectorBindings
	size := 0
	var kind string
	syntax, err := t.RenderEscapedBounded(values, func(value string) string {
		if kind != "" {
			return ""
		}
		if len(value) > limit-size || len(bindings) == limit {
			kind = "selector-limit"
			return ""
		}
		if !utf8.ValidString(value) {
			kind = "invalid-rendered-selector"
			return ""
		}
		size += len(value)
		bindings = append(bindings, value)
		return "\x00"
	}, deadline)
	if err != nil {
		return "", nil, "selector-template-" + templateError(err)
	}
	if kind != "" {
		return "", nil, kind
	}
	if len(syntax) > limit || len(syntax)-len(bindings)+size > limit {
		return "", nil, "selector-limit"
	}
	return syntax, bindings, ""
}

type cssSelection struct {
	static cssSelector
	tmpl   *cardigann.Template
	xml    bool
}

func compileCSSSelection(source string, xml bool) (cssSelection, string) {
	tmpl, kind := compileSelectorTemplate(source)
	if kind != "" {
		return cssSelection{}, kind
	}
	if tmpl != nil {
		return cssSelection{tmpl: tmpl, xml: xml}, ""
	}
	selector, ok := compileSelectorCSS(source, xml)
	if !ok {
		return cssSelection{}, "unsupported-selector"
	}
	return cssSelection{static: selector}, ""
}

func (s cssSelection) resolve(values cardigann.SearchValues, deadline time.Time) (cssSelector, string) {
	if s.tmpl == nil {
		return s.static, ""
	}
	syntax, bindings, kind := renderSelector(s.tmpl, values, maxSelectorBytes, deadline)
	if kind != "" {
		return nil, kind
	}
	selector, ok := parseCSS(syntax, s.xml, bindings)
	if !ok {
		return nil, "invalid-rendered-selector"
	}
	return selector, ""
}
