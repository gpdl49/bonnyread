// Package dotnetregex is the shared path for patterns written in .NET regex
// syntax: custom formats, profile gates, rules and indexer definitions (D1,
// PRF-098 to PRF-102, EVL-046 to EVL-048). It normalises named Unicode
// blocks, compiles on regexp2 in default (.NET) mode, bounds
// every match with a timeout, caches compiled patterns by content and puts a
// literal prefilter in front of the engine.
package dotnetregex

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/dlclark/regexp2"
)

// MatchTimeout bounds each match (PRF-099). Race-instrumented builds widen
// it; see timeout_race.go.
const MatchTimeout = 100 * time.Millisecond * timeoutScale

// ErrTimeout reports a match that exceeded MatchTimeout. Callers treat it as
// an unknown result, never as a match (PRF-102, EVL-048).
var ErrTimeout = errors.New("regex match timed out")

// CompileError reports a pattern that cannot be used. The message never
// contains the pattern, so callers can log it next to an identifier.
type CompileError struct {
	Err error
}

func (e *CompileError) Error() string { return "regex compile failed: " + e.Err.Error() }
func (e *CompileError) Unwrap() error { return e.Err }

// Key is the content address of a compiled pattern:
// sha256(normalised pattern, NUL, options) (PRF-100).
type Key [sha256.Size]byte

func keyOf(normalized string, options regexp2.RegexOptions) Key {
	optionsKey := strconv.Itoa(int(options))
	if options == regexp2.IgnoreCase {
		optionsKey = "IgnoreCase" // Keep the existing addresses for evaluation patterns.
	}
	return sha256.Sum256([]byte(normalized + "\x00" + optionsKey))
}

// Regex is an immutable compiled pattern. Only its timeout counter changes.
type Regex struct {
	normalized string
	key        Key
	re         *regexp2.Regexp
	literal    string
	timeouts   atomic.Uint64
}

// Normalized returns the pattern after block normalisation.
func (r *Regex) Normalized() string { return r.normalized }

// Key returns the content address.
func (r *Regex) Key() Key { return r.key }

// Literal returns the case-folded literal every match must contain, or ""
// when the pattern runs without a prefilter (EVL-047).
func (r *Regex) Literal() string { return r.literal }

// Timeouts counts matches that timed out since compilation.
func (r *Regex) Timeouts() uint64 { return r.timeouts.Load() }

// Slow reports whether any match has timed out. The UI marks such patterns
// (EVL-048).
func (r *Regex) Slow() bool { return r.Timeouts() > 0 }

func compileNormalized(normalized string, options regexp2.RegexOptions) (*Regex, error) {
	re, err := regexp2.Compile(normalized, options)
	if err != nil {
		return nil, &CompileError{Err: errors.New(compileReason(err))}
	}
	re.MatchTimeout = MatchTimeout
	return &Regex{
		normalized: normalized,
		key:        keyOf(normalized, options),
		re:         re,
		literal:    mandatoryLiteral(normalized),
	}, nil
}

// compileReason keeps the regexp2 error category and drops its copy of the
// pattern text.
func compileReason(err error) string {
	message := err.Error()
	if index := strings.Index(message, " in `"); index >= 0 {
		message = message[:index]
	}
	return strings.TrimPrefix(message, "error parsing regexp: ")
}

// Text is an input prepared once and matched against many patterns. It is
// not safe for concurrent use.
type Text struct {
	value  string
	runes  []rune
	folded string
	ready  bool
}

// NewText wraps a value for matching.
func NewText(value string) *Text { return &Text{value: value} }

// String returns the original value.
func (t *Text) String() string { return t.value }

func (t *Text) prepare() {
	if !t.ready {
		t.runes = []rune(t.value)
		t.folded = Fold(t.value)
		t.ready = true
	}
}

// Fold lower-cases every rune the way regexp2 does under IgnoreCase.
func Fold(value string) string { return strings.Map(unicode.ToLower, value) }

// Span is a match position in runes of the input.
type Span struct {
	Index  int
	Length int
}

// Match reports whether the pattern matches the text and where. A timeout
// returns ErrTimeout and increments the pattern's counter.
func (r *Regex) Match(text *Text) (Span, bool, error) {
	return r.match(text, sourceRegex)
}

// MatchCustomFormat is Match for a custom-format condition, whose timeouts
// are counted under their own source (PRF-102).
func (r *Regex) MatchCustomFormat(text *Text) (Span, bool, error) {
	return r.match(text, sourceCustomFormat)
}

func (r *Regex) match(text *Text, source timeoutSource) (Span, bool, error) {
	text.prepare()
	if r.literal != "" && !strings.Contains(text.folded, r.literal) {
		return Span{}, false, nil
	}
	return r.run(text, source)
}

// MatchUnfiltered skips the prefilter. Tests use it to prove the prefilter
// never changes a result.
func (r *Regex) MatchUnfiltered(text *Text) (Span, bool, error) {
	text.prepare()
	return r.run(text, sourceRegex)
}

func (r *Regex) run(text *Text, source timeoutSource) (Span, bool, error) {
	match, err := r.re.FindRunesMatch(text.runes)
	if err != nil {
		noteMatchTimeout(r, source)
		return Span{}, false, fmt.Errorf("%w after %v", ErrTimeout, MatchTimeout)
	}
	if match == nil {
		return Span{}, false, nil
	}
	return Span{Index: match.Index, Length: match.Length}, true, nil
}

// Group is one capture group of a match, in runes of the input. Group 0 is
// the whole match; Matched is false for a group that took no part.
type Group struct {
	Name    string
	Index   int
	Length  int
	Value   string
	Matched bool
}

// MatchGroups is Match that also returns the capture groups, for the regex
// test API (PRF-091). It uses the same prefilter and timeout.
func (r *Regex) MatchGroups(text *Text) ([]Group, bool, error) {
	text.prepare()
	if r.literal != "" && !strings.Contains(text.folded, r.literal) {
		return nil, false, nil
	}
	match, err := r.re.FindRunesMatch(text.runes)
	if err != nil {
		noteMatchTimeout(r, sourceRegex)
		return nil, false, fmt.Errorf("%w after %v", ErrTimeout, MatchTimeout)
	}
	if match == nil {
		return nil, false, nil
	}
	groups := make([]Group, 0, match.GroupCount())
	for _, g := range match.Groups() {
		group := Group{Name: g.Name, Matched: len(g.Captures) > 0}
		if group.Matched {
			group.Index, group.Length, group.Value = g.Index, g.Length, g.String()
		}
		groups = append(groups, group)
	}
	return groups, true, nil
}
