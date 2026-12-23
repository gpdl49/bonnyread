package main

import (
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"gopkg.in/yaml.v3"
)

const (
	maxFilterRegexArgBytes = 8 << 10
	filterRegexProbe       = "Synthetic Fixture 123 / test_ABC-123_日本語"
)

type filterRegexCounts struct {
	Regexp, ReReplace int
	Compiled, Probed  int
}

// Visit the v11 filter lists on search and selector blocks. Rows.filters
// contains row predicates, while selector maps may have arbitrary field names.
func checkFilterRegexes(root *yaml.Node, issues *validationResult) filterRegexCounts {
	var counts filterRegexCounts
	checkList := func(list *yaml.Node) {
		if list == nil || list.Kind != yaml.SequenceNode {
			return
		}
		for _, filter := range list.Content {
			name := field(filter, "name")
			switch stringValue(name) {
			case "regexp":
				counts.Regexp++
				checkFilterRegex(filter, false, &counts, issues)
			case "re_replace":
				counts.ReReplace++
				checkFilterRegex(filter, true, &counts, issues)
			}
		}
	}
	checkSelector := func(selector *yaml.Node) { checkList(field(selector, "filters")) }
	checkSelectors := func(selectors *yaml.Node, kind yaml.Kind, step int) {
		if selectors != nil && selectors.Kind == kind {
			for i := step - 1; i < len(selectors.Content); i += step {
				checkSelector(selectors.Content[i])
			}
		}
	}

	search := field(root, "search")
	checkList(field(search, "keywordsfilters"))
	checkList(field(search, "preprocessingfilters"))
	checkSelectors(field(search, "fields"), yaml.MappingNode, 2)
	rows := field(search, "rows")
	checkSelector(field(rows, "count"))
	checkSelector(field(rows, "dateheaders"))

	login := field(root, "login")
	checkSelectors(field(login, "selectorinputs"), yaml.MappingNode, 2)
	checkSelectors(field(login, "getselectorinputs"), yaml.MappingNode, 2)
	for _, block := range []*yaml.Node{login, search} {
		if errs := field(block, "error"); errs != nil && errs.Kind == yaml.SequenceNode {
			for _, item := range errs.Content {
				checkSelector(field(item, "message"))
			}
		}
	}

	download := field(root, "download")
	checkSelectors(field(download, "selectors"), yaml.SequenceNode, 1)
	checkSelector(field(field(download, "before"), "pathselector"))
	infohash := field(download, "infohash")
	checkSelector(field(infohash, "hash"))
	checkSelector(field(infohash, "title"))
	return counts
}

func checkFilterRegex(filter *yaml.Node, replace bool, counts *filterRegexCounts, issues *validationResult) {
	args := field(filter, "args")
	if args == nil {
		issues.add(filter, "filter-regex-args", false)
		return
	}
	values := []*yaml.Node{args}
	if args.Kind == yaml.SequenceNode {
		values = args.Content
	}
	want := 1
	if replace {
		want = 2
	}
	if len(values) != want {
		issues.add(args, "filter-regex-args", false)
		return
	}
	for _, value := range values {
		if !isString(value) {
			issues.add(value, "filter-regex-args", false)
			return
		}
		if len(value.Value) > maxFilterRegexArgBytes {
			issues.add(value, "filter-regex-limit", false)
			return
		}
	}

	compiled, err := probeFilterRegex(values, replace)
	if compiled {
		counts.Compiled++
	}
	switch {
	case err == nil:
		counts.Probed++
	case errors.Is(err, dotnetregex.ErrUnknownBlock):
		issues.add(values[0], "regex_unknown_block", false)
	case errors.Is(err, dotnetregex.ErrTimeout):
		issues.add(values[0], "filter-regex-timeout", false)
	case errors.Is(err, dotnetregex.ErrReplaceLimit):
		issues.add(values[0], "filter-regex-limit", false)
	default:
		issues.add(values[0], "filter-regex-invalid", false)
	}
}

func probeFilterRegex(values []*yaml.Node, replace bool) (compiled bool, err error) {
	if replace {
		re, err := dotnetregex.CompileReplacement(values[0].Value, values[1].Value)
		if err != nil {
			return false, err
		}
		_, err = re.Replace(filterRegexProbe, 32<<10, time.Now().Add(250*time.Millisecond))
		return true, err
	}
	re, err := dotnetregex.CompileCaseSensitive(values[0].Value)
	if err != nil {
		return false, err
	}
	_, _, err = re.MatchUnfiltered(dotnetregex.NewText(filterRegexProbe))
	return true, err
}
