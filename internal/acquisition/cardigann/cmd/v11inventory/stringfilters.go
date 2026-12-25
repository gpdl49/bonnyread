package main

import (
	"errors"
	"strings"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"gopkg.in/yaml.v3"
)

// The append, prepend and replace field filters follow CardigannBase.ApplyFilters in
// Prowlarr v3.1.0.5799:
//
//	replace: data = data.Replace((string)Args[0], ApplyGoTemplateText((string)Args[1], variables))
//	append:  data += ApplyGoTemplateText((string)Args, variables)
//	prepend: data = ApplyGoTemplateText((string)Args, variables) + data
//
// String.Replace(string, string) is ordinal and throws for an empty
// oldValue. ApplyGoTemplateText returns text without "{{" unchanged, so
// such arguments are literal. Templated arguments render with the row's
// .Result values so far.

// stringFilter is a compiled append, prepend or replace filter.
type stringFilter struct {
	replace bool
	prepend bool
	from    string // replace only; literal, not rendered
	text    string // literal append text or replacement
	tmpl    *cardigann.Template
}

// filterTemplateError wraps a template failure while rendering a filter
// argument, reported as field-<kind>.
type filterTemplateError struct{ err error }

func (e *filterTemplateError) Error() string { return "filter template: " + e.err.Error() }
func (e *filterTemplateError) Unwrap() error { return e.err }

// stringArg reads one filter argument scalar. YamlDotNet reads scalars into
// a dynamic as their source text, so numbers and booleans stay verbatim.
func stringArg(node *yaml.Node) (string, bool) {
	if !inputScalar(node) || len(node.Value) > maxFilterRegexArgBytes {
		return "", false
	}
	return node.Value, true
}

func compileStringFilter(name string, args *yaml.Node) (releaseFilter, string) {
	var f stringFilter
	var text string
	switch name {
	case "append", "prepend":
		f.prepend = name == "prepend"
		var ok bool
		if text, ok = stringArg(args); !ok {
			return releaseFilter{}, "unsupported-filter"
		}
	case "replace":
		if args == nil || args.Kind != yaml.SequenceNode || len(args.Content) != 2 {
			return releaseFilter{}, "unsupported-filter"
		}
		from, ok := stringArg(args.Content[0])
		if !ok {
			return releaseFilter{}, "unsupported-filter"
		}
		if text, ok = stringArg(args.Content[1]); !ok {
			return releaseFilter{}, "unsupported-filter"
		}
		f.replace, f.from = true, from
	}
	f.text = text
	if strings.Contains(text, "{{") && strings.TrimSpace(text) != "" {
		tmpl, err := cardigann.Compile(text)
		if err != nil {
			return releaseFilter{}, "field-" + templateError(err)
		}
		f.tmpl = &tmpl
	}
	return releaseFilter{str: &f}, ""
}

// apply checks the result size before allocating it.
func (f *stringFilter) apply(value string, values cardigann.SearchValues) (string, error) {
	if f.replace && f.from == "" {
		// String.Replace throws ArgumentException for an empty oldValue.
		return "", errConversionThrows
	}
	text := f.text
	if f.tmpl != nil {
		rendered, err := f.tmpl.Render(values)
		if err != nil {
			return "", &filterTemplateError{err}
		}
		text = rendered
	}
	if !f.replace {
		if len(text) > maxFilterValueBytes-len(value) {
			return "", dotnetregex.ErrReplaceLimit
		}
		if f.prepend {
			return text + value, nil
		}
		return value + text, nil
	}
	if growth := len(text) - len(f.from); growth > 0 {
		if n := strings.Count(value, f.from); n > 0 && n > (maxFilterValueBytes-len(value))/growth {
			return "", dotnetregex.ErrReplaceLimit
		}
	}
	return strings.ReplaceAll(value, f.from, text), nil
}

func isFilterTemplateError(err error) (string, bool) {
	var te *filterTemplateError
	if errors.As(err, &te) {
		return "field-" + templateError(te.err), true
	}
	return "", false
}
