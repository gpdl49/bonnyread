// Package cond is the one condition engine of EVL-037. It compiles
// conditions into a reusable form, evaluates them against Facts with
// three-valued logic, groups them with the Arr custom-format semantics of
// EVL-039 and explains every result. Custom formats, profile gates, autograb
// rules, the PCD testing UI and import-time scoring all evaluate through it.
//
// The package depends on no library or storage code (EVL-003).
package cond

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// Condition is {type, negate, required, params} (EVL-038). The parameter
// fields that apply depend on the type; values inside one condition are
// alternatives (OR), as autobrr value lists are (EVL-041).
type Condition struct {
	Name     string
	Type     Type
	Negate   bool
	Required bool

	// Patterns are .NET regular expressions for text types.
	Patterns []string
	// Values are the enumerated members for enum types, language codes
	// (with the sentinels "original" and "any"), indexer flag names, and
	// indexer ids or "tag:<name>" for the indexer type.
	Values []string
	// Except turns a language condition into "contains a language other
	// than Values" (EVL-040).
	Except bool
	// Min and Max bound range types; nil is unbounded. Size is in bytes and
	// excludes Min; every other range includes both bounds. Age is in
	// minutes.
	Min, Max *float64
}

// Compile errors.
var (
	ErrUnknownType      = errors.New("unknown condition type")
	ErrUnsupportedType  = errors.New("condition type is evaluated outside the condition engine")
	ErrMissingParameter = errors.New("condition has no parameter")
	ErrInvalidRange     = errors.New("condition range is invalid")
	ErrPattern          = errors.New("condition pattern does not compile")
)

// Error locates a compile error. Its message names the condition, not its
// pattern text.
type Error struct {
	Condition string
	Pattern   int // index in Patterns, or -1
	Err       error
}

func (e *Error) Error() string {
	if e.Pattern >= 0 {
		return fmt.Sprintf("condition %q pattern %d: %v", e.Condition, e.Pattern, e.Err)
	}
	return fmt.Sprintf("condition %q: %v", e.Condition, e.Err)
}

func (e *Error) Unwrap() error { return e.Err }

type compiled struct {
	Condition
	spec     spec
	patterns []*dotnetregex.Regex
	values   []string // canonical
	min, max float64
}

// Set is a compiled list of conditions combined with the custom-format
// rule of EVL-039. It is immutable and safe for concurrent use.
type Set struct {
	conditions []*compiled
	// groups lists condition indexes per type, in first-appearance order.
	groups [][]int
	// required lists the required conditions in group order.
	required []int
}

// Len returns the number of conditions.
func (s *Set) Len() int { return len(s.conditions) }

// Patterns returns every compiled pattern of the set, for health views.
func (s *Set) Patterns() []*dotnetregex.Regex {
	var patterns []*dotnetregex.Regex
	for _, c := range s.conditions {
		patterns = append(patterns, c.patterns...)
	}
	return patterns
}

// Compile compiles conditions through cache (nil means the shared node
// cache). It returns every error found; a set with an error must not be
// evaluated, and its owner never matches (EVL-048).
func Compile(conditions []Condition, cache *dotnetregex.Cache) (*Set, error) {
	set := &Set{}
	byType := make(map[Type]int)
	var errs []error
	for _, condition := range conditions {
		c, err := compileOne(condition, cache)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		index := len(set.conditions)
		set.conditions = append(set.conditions, c)
		group, ok := byType[c.Type]
		if !ok {
			group = len(set.groups)
			byType[c.Type] = group
			set.groups = append(set.groups, nil)
		}
		set.groups[group] = append(set.groups[group], index)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	for _, group := range set.groups {
		for _, index := range group {
			if set.conditions[index].Required {
				set.required = append(set.required, index)
			}
		}
	}
	return set, nil
}

func compileOne(condition Condition, cache *dotnetregex.Cache) (*compiled, error) {
	fail := func(pattern int, err error) error {
		return &Error{Condition: condition.Name, Pattern: pattern, Err: err}
	}
	if condition.Type == ExternalExec || condition.Type == ExternalWebhook {
		return nil, fail(-1, fmt.Errorf("%w: %s", ErrUnsupportedType, condition.Type))
	}
	s, ok := specs[condition.Type]
	if !ok {
		return nil, fail(-1, fmt.Errorf("%w: %q", ErrUnknownType, condition.Type))
	}
	c := &compiled{Condition: condition, spec: s, min: math.Inf(-1), max: math.Inf(1)}
	switch s.class {
	case classText:
		if len(condition.Patterns) == 0 {
			return nil, fail(-1, ErrMissingParameter)
		}
		for i, pattern := range condition.Patterns {
			var re *dotnetregex.Regex
			var err error
			if cache == nil {
				re, err = dotnetregex.Compile(pattern)
			} else {
				re, err = cache.Compile(pattern)
			}
			if err != nil {
				return nil, fail(i, fmt.Errorf("%w: %w", ErrPattern, err))
			}
			c.patterns = append(c.patterns, re)
		}
	case classEnum, classLanguage, classIndexerFlag, classIndexer:
		if len(condition.Values) == 0 {
			return nil, fail(-1, ErrMissingParameter)
		}
		for _, value := range condition.Values {
			switch s.class {
			case classIndexerFlag:
				value = canonicalFlag(value)
			case classIndexer:
				value = strings.TrimSpace(value)
			default:
				value = canonical(value)
			}
			if value == "" {
				return nil, fail(-1, ErrMissingParameter)
			}
			c.values = append(c.values, value)
		}
	case classRange:
		if condition.Min == nil && condition.Max == nil {
			return nil, fail(-1, ErrMissingParameter)
		}
		if condition.Min != nil {
			c.min = *condition.Min
		}
		if condition.Max != nil {
			c.max = *condition.Max
		}
		if math.IsNaN(c.min) || math.IsNaN(c.max) || c.min > c.max {
			return nil, fail(-1, ErrInvalidRange)
		}
	case classBool:
	}
	return c, nil
}
