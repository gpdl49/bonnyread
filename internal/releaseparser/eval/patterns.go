package main

import (
	"fmt"
	"regexp"
	"time"

	"github.com/dlclark/regexp2"
)

type patternSpec struct {
	id, expression string
	ignoreCase     bool
	hybrid         bool
	features       []string
}

type patternCoverage struct {
	ID              string   `json:"id"`
	RE2Compiles     bool     `json:"re2_compiles"`
	Regexp2Features []string `json:"regexp2_features,omitempty"`
}

type cascade struct {
	patterns map[string]*regexp2.Regexp
	coverage []patternCoverage
	hybrid   []patternCoverage
}

// Freeze the four acquisition patterns used in the PR #6 baseline at
// 2781c5c53c6d7ab352186835a6cd274f2b11fa17.
var baselinePatterns = []patternSpec{
	{id: "acquisition.structure", expression: `^(?<title>.+?)[. _-]+(?<year>(?:19|20)\d{2})(?!\d)(?<quality>.*)$`, ignoreCase: true, hybrid: true, features: []string{"negative lookahead"}},
	{id: "acquisition.resolutions", expression: `(?<!\d)(?<resolution>2160|1080|720|480)p(?!\w)`, ignoreCase: true, features: []string{"negative lookbehind", "negative lookahead"}},
	{id: "acquisition.webdl", expression: `(?:^|[. _-])WEB[. _-]?DL(?:$|[. _-])`, ignoreCase: true},
	{id: "acquisition.h264", expression: `(?:^|[. _-])[HX][. _-]?264(?:$|[. _-])`, ignoreCase: true},
}

func newCascade() (cascade, error) {
	c := cascade{patterns: make(map[string]*regexp2.Regexp)}
	for _, spec := range append(baselinePatterns, evalPatterns...) {
		if _, duplicate := c.patterns[spec.id]; duplicate {
			return cascade{}, fmt.Errorf("duplicate rule ID %s", spec.id)
		}
		var options regexp2.RegexOptions
		re2 := spec.expression
		if spec.ignoreCase {
			options = regexp2.IgnoreCase
			re2 = "(?i)" + re2
		}
		pattern, err := regexp2.Compile(spec.expression, options)
		if err != nil {
			return cascade{}, fmt.Errorf("compile %s: %w", spec.id, err)
		}
		pattern.MatchTimeout = 250 * time.Millisecond
		c.patterns[spec.id] = pattern
		_, re2Err := regexp.Compile(re2)
		coverage := patternCoverage{spec.id, re2Err == nil, spec.features}
		if coverage.RE2Compiles != (len(spec.features) == 0) {
			return cascade{}, fmt.Errorf("RE2 feature inventory disagrees with compile result for %s: %v", spec.id, re2Err)
		}
		c.coverage = append(c.coverage, coverage)
		if spec.hybrid {
			c.hybrid = append(c.hybrid, coverage)
		}
	}
	return c, nil
}

// Keep one error per parse. No further rules run after a failed match.
type cascadeMatch struct {
	patterns map[string]*regexp2.Regexp
	err      error
}

func (m *cascadeMatch) find(id, title string) *regexp2.Match {
	if m.err != nil {
		return nil
	}
	match, err := m.patterns[id].FindStringMatch(title)
	if err != nil {
		m.err = fmt.Errorf("%s: %w", id, err)
	}
	return match
}

func (m *cascadeMatch) all(id, title string) []*regexp2.Match {
	var matches []*regexp2.Match
	for match := m.find(id, title); match != nil; {
		matches = append(matches, match)
		next, err := m.patterns[id].FindNextMatch(match)
		if err != nil {
			m.err = fmt.Errorf("%s: %w", id, err)
			break
		}
		match = next
	}
	return matches
}

func capture(match *regexp2.Match, name string) string {
	if match != nil {
		if group := match.GroupByName(name); group != nil {
			return group.String()
		}
	}
	return ""
}
