package main

import (
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
	"golang.org/x/net/html"
	"gopkg.in/yaml.v3"
)

// This file implements the v11 RowsBlock subset that the offline fixture
// extractor accepts, following Prowlarr's CardigannParser:
//
//   - filters: andmatch and strdump row filters
//   - after (HTML): merge each row with the following rows
//   - count (JSON): no Releases when the selected count is below one
//   - missingAttributeEqualsNoResults (JSON): a missing rows array is empty,
//     and a rows array element without rows.attribute is skipped
//   - attribute and multiple (JSON): read each row from an attribute of the
//     rows array element, or expand an array of objects into rows
//
// Other RowsBlock keys fail with a fixed unsupported-rows-<key> code.

const (
	maxRowsAfter   = 16
	maxRowFilters  = 16
	andmatchFilter = "andmatch"
)

type rowsBlock struct {
	selector         string
	template         *cardigann.Template // JSON only, templated selector
	after            int
	count            *releaseField // JSON only
	missingNoResults bool          // JSON only
	attribute        []string      // JSON only
	multiple         bool          // JSON only
	andmatch         bool
	filters          int // filters used by count
}

// rowsKeys lists the RowsBlock properties of the pinned v11 schema.
var rowsKeys = map[string]bool{
	"selector": true, "filters": true, "after": true, "count": true, "missingAttributeEqualsNoResults": true,
	"dateheaders": true, "attribute": true, "optional": true, "multiple": true, "case": true, "remove": true, "text": true,
}

func compileRows(rows *yaml.Node, isHTML bool) (rowsBlock, string) {
	var r rowsBlock
	if rows == nil || rows.Kind != yaml.MappingNode || !isString(field(rows, "selector")) {
		return r, "unsupported-rows"
	}
	seen := map[string]bool{}
	for i := 0; i < len(rows.Content); i += 2 {
		key, value := rows.Content[i], rows.Content[i+1]
		if !isString(key) || !rowsKeys[key.Value] || seen[key.Value] {
			return r, "unsupported-rows"
		}
		seen[key.Value] = true
		var kind string
		switch name := key.Value; {
		case name == "selector":
			r.selector = value.Value
		case name == "filters":
			r.andmatch, kind = compileRowFilters(value)
		case name == "after" && isHTML:
			r.after, kind = compileAfter(value)
		case name == "count" && !isHTML:
			var f releaseField
			f, r.filters, kind = compileField("count", value, false, maxReleaseFilters)
			r.count = &f
		case name == "missingAttributeEqualsNoResults" && !isHTML:
			if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!bool" || value.Decode(&r.missingNoResults) != nil {
				kind = "unsupported-rows"
			}
		case name == "attribute" && !isHTML:
			var ok bool
			if r.attribute, ok = compileSelector(stringValue(value)); !isString(value) || !ok || len(r.attribute) == 0 {
				kind = "unsupported-rows-attribute"
			}
		case name == "multiple" && !isHTML:
			if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!bool" || value.Decode(&r.multiple) != nil {
				kind = "unsupported-rows"
			}
		default:
			kind = "unsupported-rows-" + strings.ToLower(name)
		}
		if kind != "" {
			return rowsBlock{}, kind
		}
	}
	if !isHTML && strings.Contains(r.selector, "{{") {
		tmpl, err := cardigann.Compile(r.selector)
		if err != nil {
			return rowsBlock{}, "unsupported-rows"
		}
		r.template = &tmpl
	}
	return r, ""
}

// jsonSelector compiles the JSON rows selector. Cardigann renders a templated
// one with the configuration variables only, without the query or keywords.
func (r rowsBlock) jsonSelector(values cardigann.SearchValues) (jsonPredicate, bool) {
	selector := r.selector
	if r.template != nil {
		var err error
		selector, err = r.template.Render(cardigann.SearchValues{Config: values.Config, Today: values.Today})
		if err != nil {
			return jsonPredicate{}, false
		}
	}
	return parseJSONSelector(selector)
}

// compileRowFilters accepts the andmatch and strdump row filters and reports
// whether andmatch is present. Prowlarr ignores the arguments of both: andmatch
// filters by the search terms after parsing, and strdump only logs the row.
func compileRowFilters(list *yaml.Node) (bool, string) {
	if list.Kind != yaml.SequenceNode || len(list.Content) > maxRowFilters {
		return false, "unsupported-row-filter"
	}
	andmatch := false
	for _, filter := range list.Content {
		name := stringValue(field(filter, "name"))
		if !onlyKeys(filter, "name", "args") || (name != andmatchFilter && name != "strdump") {
			return false, "unsupported-row-filter"
		}
		if args := field(filter, "args"); args != nil && !scalarOrScalarList(args) {
			return false, "unsupported-row-filter"
		}
		andmatch = andmatch || name == andmatchFilter
	}
	return andmatch, ""
}

func scalarOrScalarList(node *yaml.Node) bool {
	if node.Kind == yaml.ScalarNode {
		return node.ShortTag() != "!!null"
	}
	if node.Kind != yaml.SequenceNode {
		return false
	}
	for _, item := range node.Content {
		if item.Kind != yaml.ScalarNode || item.ShortTag() == "!!null" {
			return false
		}
	}
	return true
}

func compileAfter(node *yaml.Node) (int, string) {
	var after int
	if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!int" || node.Decode(&after) != nil || after > maxRowsAfter {
		return 0, "unsupported-rows"
	}
	return max(after, 0), ""
}

// mergeAfter appends the child nodes of the after rows that follow each row
// to that row, in document order, and drops the merged rows. Cardigann fails
// the response when the rows do not divide into complete groups.
func mergeAfter(rows []*html.Node, after int) ([]*html.Node, bool) {
	merged := make([]*html.Node, 0, len(rows)/(after+1))
	for i := 0; i < len(rows); i += after + 1 {
		if i+after >= len(rows) {
			return nil, false
		}
		current := rows[i]
		for _, next := range rows[i+1 : i+after+1] {
			for child := next.FirstChild; child != nil; child = next.FirstChild {
				next.RemoveChild(child)
				current.AppendChild(child)
			}
		}
		merged = append(merged, current)
	}
	return merged, true
}

// countBelowOne evaluates rows.count against the whole JSON document.
// Cardigann ignores every failure of this selector, and only a value that
// parses as a 32-bit integer below one yields no Releases.
func countBelowOne(doc any, count releaseField, values cardigann.SearchValues, deadline time.Time, now clock) bool {
	var (
		result  string
		present bool
		kind    string
	)
	if count.text != nil {
		rendered, err := count.text.Render(values)
		result, present, kind = rendered, err == nil, ""
	} else {
		result, present, kind = jsonField(doc, count, values)
	}
	if kind != "" {
		return false
	}
	result, present, fate, kind := finishField(count, result, present, values, deadline, now)
	if kind != "" || fate != fieldKept || !present {
		return false
	}
	n, err := strconv.ParseInt(strings.Trim(result, "\t\n\v\f\r "), 10, 32)
	return err == nil && n < 1
}

// idQueryKeys are the template query values that make a search an ID search,
// which andmatch does not filter.
var idQueryKeys = []string{"IMDBID", "IMDBIDShort", "TMDBID", "TVDBID", "TVRageID", "TVMazeID", "TraktID", "DoubanID"}

// andmatchTerms splits the search keywords as Prowlarr's
// FilterReleasesByQuery does: on runs of non-word characters, dropping terms
// of one UTF-16 code unit and the common words and, the, an and of. active is
// false for a keyword-less or ID search, which andmatch leaves unfiltered.
func andmatchTerms(andmatch bool, values cardigann.SearchValues) ([]string, bool) {
	if !andmatch || strings.TrimSpace(values.Keywords) == "" {
		return nil, false
	}
	for _, key := range idQueryKeys {
		if strings.TrimSpace(values.Query[key]) != "" {
			return nil, false
		}
	}
	var terms []string
	for _, term := range strings.FieldsFunc(values.Keywords, func(r rune) bool { return !isDotNetWord(r) }) {
		if utf16Len(term) <= 1 {
			continue
		}
		switch strings.ToLower(term) {
		case "and", "the", "an", "of":
			continue
		}
		terms = append(terms, strings.ToLower(term))
	}
	return terms, true
}

// isDotNetWord reports whether r is in .NET's \w class.
func isDotNetWord(r rune) bool {
	return unicode.In(r, unicode.L, unicode.Mn, unicode.Nd, unicode.Pc)
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// matchesTerms keeps a title that contains the term of a one-term search, or
// at least two terms of a longer one, ignoring case; a search without terms
// keeps nothing. Releases in this subset have
// no description, which Prowlarr also searches.
func matchesTerms(title string, terms []string) bool {
	title = strings.ToLower(title)
	matches := 0
	for _, term := range terms {
		if strings.Contains(title, term) {
			matches++
		}
	}
	if len(terms) > 1 {
		return matches > 1
	}
	return matches > 0
}
