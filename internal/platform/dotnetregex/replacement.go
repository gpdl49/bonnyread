package dotnetregex

import (
	"errors"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/dlclark/regexp2/syntax"
)

// ErrReplaceLimit indicates an exhausted replacement output or work budget.
var ErrReplaceLimit = errors.New("regex replacement limit exceeded")

// Replacement is an immutable, case-sensitive Cardigann replacement. Inline
// pattern options still apply.
type Replacement struct {
	pattern *Regex
	data    *syntax.ReplacerData
	numbers []int
}

// CompileReplacement compiles the pattern and .NET substitution together.
func CompileReplacement(pattern, replacement string) (*Replacement, error) {
	compiled, err := CompileCaseSensitive(pattern)
	if err != nil {
		return nil, err
	}
	numbers := compiled.re.GetGroupNumbers()
	slots := make(map[int]int, len(numbers))
	for _, number := range numbers {
		slots[number] = number
	}
	names := make(map[string]int, len(numbers))
	for _, name := range compiled.re.GetGroupNames() {
		names[name] = compiled.re.GroupNumberFromName(name)
	}
	data, err := syntax.NewReplacerData(replacement, slots, len(numbers), names, syntax.RegexOptions(regexp2.None))
	if err != nil {
		return nil, &CompileError{Err: errors.New("invalid replacement")}
	}
	return &Replacement{pattern: compiled, data: data, numbers: numbers}, nil
}

// Replace uses individual match calls because regexp2.Replace does not
// propagate errors from subsequent matches and can build unbounded output.
func (r *Replacement) Replace(input string, maxBytes int, deadline time.Time) (string, error) {
	const maxMatchCalls = 1024
	if len(input) > maxBytes {
		return "", ErrReplaceLimit
	}
	text := []rune(input)
	var output strings.Builder
	write := func(value string) bool {
		if len(value) > maxBytes-output.Len() {
			return false
		}
		output.WriteString(value)
		return true
	}
	var match *regexp2.Match
	end := 0
	for calls := range maxMatchCalls {
		if !time.Now().Before(deadline) {
			return "", ErrReplaceLimit
		}
		var err error
		if calls == 0 {
			match, err = r.pattern.re.FindRunesMatch(text)
		} else {
			match, err = r.pattern.re.FindNextMatch(match)
		}
		if err != nil {
			noteMatchTimeout(r.pattern, sourceCardigann)
			return "", ErrTimeout
		}
		if !time.Now().Before(deadline) {
			return "", ErrReplaceLimit
		}
		if match == nil {
			if calls == 0 {
				return input, nil
			}
			if !write(string(text[end:])) {
				return "", ErrReplaceLimit
			}
			return output.String(), nil
		}
		if !write(string(text[end:match.Index])) {
			return "", ErrReplaceLimit
		}
		end = match.Index + match.Length
		for _, rule := range r.data.Rules {
			if !write(r.expand(rule, match, text, end)) {
				return "", ErrReplaceLimit
			}
		}
	}
	return "", ErrReplaceLimit
}

// regexp2's ReplacerData stores literal indexes as nonnegative rules, the
// four special substitutions as -1 through -4, and capture numbers as -5-n.
func (r *Replacement) expand(rule int, match *regexp2.Match, text []rune, end int) string {
	switch {
	case rule >= 0:
		return r.data.Strings[rule]
	case rule == -1:
		return string(text)
	case rule == -2:
		return match.GroupByNumber(r.numbers[len(r.numbers)-1]).String()
	case rule == -3:
		return string(text[end:])
	case rule == -4:
		return string(text[:match.Index])
	default:
		return match.GroupByNumber(-5 - rule).String()
	}
}
