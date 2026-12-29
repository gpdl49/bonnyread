package movie

import (
	"time"

	"github.com/dlclark/regexp2"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// matchTimeout bounds each match. Production builds use 250 ms. See
// timeout_race.go for race-instrumented test builds.
const matchTimeout = 250 * time.Millisecond * matchTimeoutScale

func compile(expression string) *regexp2.Regexp {
	pattern, err := dotnetregex.Normalize(expression)
	if err != nil {
		panic(err)
	}
	rule := regexp2.MustCompile(pattern, regexp2.IgnoreCase)
	rule.MatchTimeout = matchTimeout
	return rule
}

// matcher retains the first error and prevents further matching on a parse
// after its first failed match. Rules are read-only after compilation.
type matcher struct {
	err error
	mode
}

func (m *matcher) find(rule *regexp2.Regexp, input []rune) *regexp2.Match {
	return m.findFrom(rule, input, 0)
}

// findFrom starts the scan at start. Lookbehinds and word boundaries still
// see the input before start, and match indexes stay relative to input.
func (m *matcher) findFrom(rule *regexp2.Regexp, input []rune, start int) *regexp2.Match {
	if m.err != nil || len(input) == 0 {
		return nil
	}
	match, err := rule.FindRunesMatchStartingAt(input, start)
	if err != nil {
		m.err = ErrMatchTimeout
	}
	return match
}

func (m *matcher) all(rule *regexp2.Regexp, input []rune) []*regexp2.Match {
	var matches []*regexp2.Match
	for match := m.find(rule, input); match != nil; {
		matches = append(matches, match)
		next, err := rule.FindNextMatch(match)
		if err != nil {
			m.err = ErrMatchTimeout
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
