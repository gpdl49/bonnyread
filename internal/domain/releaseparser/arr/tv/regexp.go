package tv

import (
	"time"

	"github.com/dlclark/regexp2"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// matchTimeout bounds each match of the Sonarr cascade.
const matchTimeout = 250 * time.Millisecond * matchTimeoutScale

type rule struct{ *regexp2.Regexp }

type replacement struct {
	rule *rule
	with string
}

func ignoreCase(expression string) *rule { return compile(expression, regexp2.IgnoreCase) }

func caseSensitive(expression string) *rule { return compile(expression, regexp2.None) }

func compile(expression string, options regexp2.RegexOptions) *rule {
	pattern, err := dotnetregex.Normalize(expression)
	if err != nil {
		panic(err)
	}
	compiled := regexp2.MustCompile(pattern, options)
	compiled.MatchTimeout = matchTimeout
	return &rule{compiled}
}

// matcher keeps the first match error. Once a match times out no further
// rule runs and the parse fails.
type matcher struct{ err error }

func (m *matcher) find(r *rule, input string) *regexp2.Match {
	if m.err != nil {
		return nil
	}
	match, err := r.FindStringMatch(input)
	if err != nil {
		m.err = ErrMatchTimeout
		return nil
	}
	return match
}

func (m *matcher) all(r *rule, input string) []*regexp2.Match {
	var matches []*regexp2.Match
	for match := m.find(r, input); match != nil; {
		matches = append(matches, match)
		next, err := r.FindNextMatch(match)
		if err != nil {
			m.err = ErrMatchTimeout
			return nil
		}
		match = next
	}
	return matches
}

func (m *matcher) replace(r *rule, input, with string) string {
	if m.err != nil {
		return input
	}
	output, err := r.Replace(input, with, -1, -1)
	if err != nil {
		m.err = ErrMatchTimeout
		return input
	}
	return output
}

func group(match *regexp2.Match, name string) *regexp2.Group {
	if match == nil {
		return nil
	}
	if g := match.GroupByName(name); g != nil && len(g.Captures) > 0 {
		return g
	}
	return nil
}

func value(match *regexp2.Match, name string) string {
	if g := group(match, name); g != nil {
		return g.String()
	}
	return ""
}
