package engine

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"go.yaml.in/yaml/v4"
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
	// A templated re_replace replacement is rendered for each value.
	pattern     string
	replaceTmpl *cardigann.Template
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
		case "append", "prepend", "replace", "split", "trim", "tolower", "toupper",
			"urlencode", "urldecode", "htmldecode", "diacritics", "validate":
			compiled, kind := compileStringFilter(name, field(filter, "args"))
			if kind != "" {
				return nil, kind
			}
			filters = append(filters, compiled)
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
		if replacement := args[len(args)-1].Value; name == "re_replace" && strings.Contains(replacement, "{{") && strings.TrimSpace(replacement) != "" {
			// Prowlarr renders only the replacement, not the pattern.
			tmpl, compileErr := cardigann.Compile(replacement)
			if compileErr != nil {
				return nil, "field-" + templateError(compileErr)
			}
			compiled.pattern, compiled.replaceTmpl = args[0].Value, &tmpl
			_, err = dotnetregex.CompileCaseSensitive(compiled.pattern)
		} else if name == "re_replace" {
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
// template values, read by templated filter arguments.
func applyFieldFilters(filters []releaseFilter, value string, values cardigann.SearchValues, deadline time.Time, now clock) (string, error) {
	for _, filter := range filters {
		if len(value) > maxFilterValueBytes || !time.Now().Before(deadline) {
			return "", dotnetregex.ErrReplaceLimit
		}
		var err error
		if filter.replaceTmpl != nil {
			var rendered string
			if rendered, err = filter.replaceTmpl.Render(values); err != nil {
				return "", &filterTemplateError{err}
			}
			if filter.replacement, err = dotnetregex.CompileReplacement(filter.pattern, rendered); err != nil {
				return "", err
			}
		}
		if filter.str != nil {
			value, err = filter.str.apply(value, values)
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
