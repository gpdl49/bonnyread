package main

import (
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"gopkg.in/yaml.v3"
)

const (
	maxReleaseFilters   = 128
	maxFilterValueBytes = 32 << 10
	releaseFilterBudget = 2 * time.Second
)

type releaseFilter struct {
	capture     *regexp2.Regexp
	replacement *dotnetregex.Replacement
}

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
		if !onlyKeys(filter, "name", "args") || (name != "regexp" && name != "re_replace") {
			return nil, "unsupported-filter"
		}
		args, _, kind := filterRegexArgs(filter, name == "re_replace")
		if kind != "" {
			return nil, kind
		}
		var compiled releaseFilter
		var err error
		if name == "re_replace" {
			if strings.Contains(args[1].Value, "{{") {
				return nil, "unsupported-filter"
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

func applyReleaseFilters(filters []releaseFilter, value string, deadline time.Time) (string, error) {
	for _, filter := range filters {
		if len(value) > maxFilterValueBytes || !time.Now().Before(deadline) {
			return "", dotnetregex.ErrReplaceLimit
		}
		var err error
		value, err = filter.apply(value, deadline)
		if err != nil {
			return "", err
		}
		if !time.Now().Before(deadline) {
			return "", dotnetregex.ErrReplaceLimit
		}
	}
	return value, nil
}

func (filter releaseFilter) apply(value string, deadline time.Time) (string, error) {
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
