package main

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"gopkg.in/yaml.v3"
)

const (
	maxReleaseFilters   = 128
	maxFilterValueBytes = 32 << 10
	releaseFilterBudget = 2 * time.Second
)

// releaseFilter is one field filter: a regexp capture, a re_replace
// replacement, a dateparse or timeparse layout, the timeago, reltime or
// fuzzytime date filters, or a querystring parameter lookup.
type releaseFilter struct {
	capture     *regexp2.Regexp
	replacement *dotnetregex.Replacement
	layout      *dateLayout
	date        string // "timeago" or "fuzzytime"
	query       *string
	str         *stringFilter
	templated   *templatedReplacement
	transform   func(string) (string, error) // split and trim
}

// maxQueryParamBytes bounds a querystring parameter name.
const maxQueryParamBytes = 1 << 10

func compileReleaseFilters(list *yaml.Node, remaining int) ([]releaseFilter, string) {
	if list == nil {
		return nil, ""
	}
	if list.Kind != yaml.SequenceNode {
		return nil, "unsupported-filter"
	}
	if len(list.Content) > remaining {
		return nil, "filter-regex-limit"
	}
	filters := make([]releaseFilter, 0, len(list.Content))
	for _, filter := range list.Content {
		name := stringValue(field(filter, "name"))
		if !onlyKeys(filter, "name", "args") {
			return nil, "unsupported-filter"
		}
		switch name {
		case "regexp", "re_replace":
		case "append", "prepend", "replace":
			compiled, kind := compileStringFilter(name, field(filter, "args"))
			if kind != "" {
				return nil, kind
			}
			filters = append(filters, compiled)
			continue
		case "split", "trim":
			transform, ok := compileTransform(name, field(filter, "args"))
			if !ok {
				return nil, "unsupported-filter"
			}
			filters = append(filters, releaseFilter{transform: transform})
			continue
		case "dateparse", "timeparse":
			args := field(filter, "args")
			if !isString(args) || strings.Contains(args.Value, "{{") {
				return nil, "unsupported-filter"
			}
			layout, ok := compileDateLayout(args.Value)
			if !ok {
				return nil, "unsupported-date-layout"
			}
			filters = append(filters, releaseFilter{layout: layout})
			continue
		case "querystring":
			// Prowlarr casts the arguments to one string and does not render
			// them as a template.
			args := field(filter, "args")
			if !isString(args) || len(args.Value) > maxQueryParamBytes {
				return nil, "unsupported-filter"
			}
			name := args.Value
			filters = append(filters, releaseFilter{query: &name})
			continue
		case "timeago", "reltime", "fuzzytime":
			// Prowlarr ignores the arguments of these filters.
			if args := field(filter, "args"); args != nil && !scalarOrScalarList(args) {
				return nil, "unsupported-filter"
			}
			date := "fuzzytime"
			if name != date {
				date = "timeago"
			}
			filters = append(filters, releaseFilter{date: date})
			continue
		default:
			return nil, "unsupported-filter"
		}
		args, _, kind := filterRegexArgs(filter, name == "re_replace")
		if kind != "" {
			return nil, kind
		}
		var compiled releaseFilter
		var err error
		if name == "re_replace" {
			// Cardigann renders only the replacement as a template.
			if strings.Contains(args[0].Value, "{{") {
				return nil, "unsupported-filter"
			}
			if strings.Contains(args[1].Value, "{{") {
				var kind string
				if compiled.templated, kind = compileTemplatedReplacement(args[0].Value, args[1].Value); kind != "" {
					return nil, kind
				}
				filters = append(filters, compiled)
				continue
			}
			compiled.replacement, err = dotnetregex.CompileReplacement(args[0].Value, args[1].Value)
		} else {
			compiled.capture, err = compileCapture(args[0].Value)
		}
		if err != nil {
			return nil, filterRegexError(err)
		}
		filters = append(filters, compiled)
	}
	return filters, ""
}

func compileCapture(pattern string) (*regexp2.Regexp, error) {
	compiled, err := dotnetregex.CompileCaseSensitive(pattern)
	if err != nil {
		return nil, err
	}
	// The shared wrapper exposes the whole match span. The offline extractor
	// needs group 1, so keep a capture-capable matcher for this definition.
	capture, err := regexp2.Compile(compiled.Normalized(), regexp2.None)
	if err != nil {
		return nil, err
	}
	capture.MatchTimeout = dotnetregex.MatchTimeout
	return capture, nil
}

func applyReleaseFilters(filters []releaseFilter, value string, deadline time.Time, now clock) (string, error) {
	return applyFieldFilters(filters, value, cardigann.SearchValues{}, deadline, now)
}

// applyFieldFilters applies filters in order. values are the row's
// template values, read by templated append and replace arguments.
func applyFieldFilters(filters []releaseFilter, value string, values cardigann.SearchValues, deadline time.Time, now clock) (string, error) {
	for _, filter := range filters {
		if len(value) > maxFilterValueBytes || !time.Now().Before(deadline) {
			return "", dotnetregex.ErrReplaceLimit
		}
		var err error
		if filter.str != nil {
			value, err = filter.str.apply(value, values)
		} else if filter.templated != nil {
			value, err = filter.templated.apply(value, values, deadline)
		} else if filter.transform != nil {
			value, err = filter.transform(value)
		} else {
			value, err = filter.apply(value, deadline, now)
		}
		if err != nil {
			return "", err
		}
		if !time.Now().Before(deadline) {
			return "", dotnetregex.ErrReplaceLimit
		}
	}
	return value, nil
}

func (filter releaseFilter) apply(value string, deadline time.Time, now clock) (string, error) {
	switch {
	case filter.query != nil:
		return queryArgument(value, *filter.query)
	case filter.layout != nil:
		return filter.layout.apply(value, now)
	case filter.date == "timeago":
		t, err := fromTimeAgo(value, now)
		if err != nil {
			return "", err
		}
		return formatRFC1123Z(t), nil
	case filter.date == "fuzzytime":
		t, err := fromUnknown(value, now)
		if err != nil {
			return "", err
		}
		return formatRFC1123Z(t), nil
	}
	if filter.replacement != nil {
		return filter.replacement.Replace(value, maxFilterValueBytes, deadline)
	}
	match, err := filter.capture.FindStringMatch(value)
	if err != nil {
		return "", dotnetregex.ErrTimeout
	}
	if match != nil {
		if group := match.GroupByNumber(1); group != nil {
			return group.String(), nil
		}
	}
	return "", nil
}

// templatedReplacement is a re_replace whose replacement is a template over
// the row values. The last compiled form is reused while rows render the same
// text.
type templatedReplacement struct {
	pattern, text string
	tmpl          cardigann.Template
	compiled      *dotnetregex.Replacement
}

func compileTemplatedReplacement(pattern, replacement string) (*templatedReplacement, string) {
	if _, err := dotnetregex.CompileCaseSensitive(pattern); err != nil {
		return nil, filterRegexError(err)
	}
	tmpl, err := cardigann.Compile(replacement)
	if err != nil {
		return nil, "field-" + templateError(err)
	}
	return &templatedReplacement{pattern: pattern, tmpl: tmpl}, ""
}

func (f *templatedReplacement) apply(value string, values cardigann.SearchValues, deadline time.Time) (string, error) {
	text, err := f.tmpl.Render(values)
	if err != nil {
		return "", &filterTemplateError{err}
	}
	if len(text) > maxFilterRegexArgBytes {
		return "", dotnetregex.ErrReplaceLimit
	}
	if f.compiled == nil || f.text != text {
		compiled, err := dotnetregex.CompileReplacement(f.pattern, text)
		if err != nil {
			return "", err
		}
		f.compiled, f.text = compiled, text
	}
	return f.compiled.Replace(value, maxFilterValueBytes, deadline)
}

// compileTransform compiles split and trim as CardigannBase.ApplyFilters runs
// them: split takes the first character of its separator and a part index,
// negative from the end; trim takes the first character of its argument, or
// white space without one. An index outside the parts and an empty argument
// throw. Separators outside the Basic Multilingual Plane are rejected,
// since .NET would take half of a surrogate pair.
func compileTransform(name string, args *yaml.Node) (func(string) (string, error), bool) {
	first := func(s string) (string, bool) {
		r, n := utf8.DecodeRuneInString(s)
		return s[:n], r <= 0xFFFF
	}
	if name == "trim" {
		if args == nil {
			return func(v string) (string, error) { return strings.TrimSpace(v), nil }, true
		}
		cutset, ok := stringArg(args)
		if !ok {
			return nil, false
		}
		cut, ok := first(cutset)
		return func(v string) (string, error) {
			if cut == "" {
				return "", errConversionThrows
			}
			return strings.Trim(v, cut), nil
		}, ok
	}
	if args == nil || args.Kind != yaml.SequenceNode || len(args.Content) != 2 {
		return nil, false
	}
	separator, ok := stringArg(args.Content[0])
	if !ok {
		return nil, false
	}
	position, ok := stringArg(args.Content[1])
	index, err := strconv.ParseInt(position, 10, 32)
	sep, bmp := first(separator)
	if !ok || err != nil || !bmp {
		return nil, false
	}
	return func(v string) (string, error) {
		if sep == "" {
			return "", errConversionThrows
		}
		parts := strings.Split(v, sep)
		i := int(index)
		if i < 0 {
			i += len(parts)
		}
		if i < 0 || i >= len(parts) {
			return "", errConversionThrows
		}
		return parts[i], nil
	}, true
}
