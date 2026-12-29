// Package backlog is the search queue's "when to search" side
// (05-downloads.md §16): BacklogRule candidate sets built from the wanted
// queries, the Profilarr-style filter DSL that narrows them, and the
// selectors and cycles that pick what to search next.
package backlog

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// Node is a filter node.
type Node = model.FilterNode

// Filter limits (a rule is configuration, not a query language).
const (
	maxFilterDepth = 8
	maxFilterNodes = 200
)

type fieldType int

const (
	typeString fieldType = iota
	typeStrings
	typeBool
	typeNumber
	typeDate
)

// Fields are the library fields a filter rule can test, generalised over
// the unified catalog (02-domain-model.md). Values a media kind does not
// have (a movie's season) are null, which every comparison except is_not
// and not_contains treats as no match.
var fields = map[string]fieldType{
	"media_kind":      typeString,
	"slot":            typeString,
	"item_kind":       typeString,
	"title":           typeString,
	"series_title":    typeString,
	"series_status":   typeString,
	"coverage":        typeString,
	"monitored":       typeBool,
	"special":         typeBool,
	"reason":          typeStrings,
	"quality":         typeStrings,
	"release_group":   typeStrings,
	"quality_profile": typeNumber,
	"year":            typeNumber,
	"season_number":   typeNumber,
	"episode_number":  typeNumber,
	"size":            typeNumber,
	"release_date":    typeDate,
	"last_searched":   typeDate,
}

// unavailable are Profilarr filter fields whose library data bonnyread does
// not hold yet; a rule naming one is rejected rather than silently
// matching nothing.
var unavailable = []string{"genres", "tags", "tmdb_rating", "imdb_rating", "popularity", "studio", "collection",
	"original_language", "custom_formats", "minimum_availability", "date_added", "runtime"}

var operators = map[fieldType][]string{
	typeString:  {"is", "is_not", "in", "not_in", "contains", "not_contains", "starts_with", "ends_with"},
	typeStrings: {"contains", "not_contains", "is_empty", "is_not_empty"},
	typeBool:    {"is", "is_not"},
	typeNumber:  {"eq", "neq", "gt", "gte", "lt", "lte", "between", "in", "not_in"},
	typeDate:    {"before", "after", "in_last", "not_in_last", "between", "is_empty", "is_not_empty"},
}

// Values is one candidate's field values.
type Values struct {
	Strings map[string]string
	Sets    map[string][]string
	Bools   map[string]bool
	Numbers map[string]float64 // absent = null
	Dates   map[string]time.Time
}

// FieldError reports an invalid filter node by its path, such as
// "children[1].value".
type FieldError struct {
	Path   string
	Detail string
}

func (e *FieldError) Error() string { return e.Path + ": " + e.Detail }

// Validate checks a filter. A nil filter matches every candidate.
func Validate(node *model.FilterNode) error {
	if node == nil {
		return nil
	}
	count := 0
	return validate(node, "filter", 1, &count)
}

func validate(n *model.FilterNode, path string, depth int, count *int) error {
	*count++
	if *count > maxFilterNodes {
		return &FieldError{path, fmt.Sprintf("a filter may have at most %d nodes", maxFilterNodes)}
	}
	if depth > maxFilterDepth {
		return &FieldError{path, fmt.Sprintf("groups may nest at most %d deep", maxFilterDepth)}
	}
	switch n.Type {
	case "group":
		if n.Match != "all" && n.Match != "any" {
			return &FieldError{path + ".match", `must be "all" or "any"`}
		}
		if n.Field != "" || n.Operator != "" || n.Value != nil {
			return &FieldError{path, "a group has no field, operator or value"}
		}
		for i := range n.Children {
			if err := validate(&n.Children[i], fmt.Sprintf("%s.children[%d]", path, i), depth+1, count); err != nil {
				return err
			}
		}
		return nil
	case "rule":
		if len(n.Children) > 0 || n.Match != "" {
			return &FieldError{path, "a rule has no match or children"}
		}
		if slices.Contains(unavailable, n.Field) {
			return &FieldError{path + ".field", fmt.Sprintf("%q is not available in this version", n.Field)}
		}
		kind, ok := fields[n.Field]
		if !ok {
			return &FieldError{path + ".field", fmt.Sprintf("unknown field %q", n.Field)}
		}
		if !slices.Contains(operators[kind], n.Operator) {
			return &FieldError{path + ".operator", fmt.Sprintf("%q does not apply to %s (one of %s)", n.Operator, n.Field,
				strings.Join(operators[kind], ", "))}
		}
		if err := checkValue(kind, n.Operator, n.Value); err != nil {
			return &FieldError{path + ".value", err.Error()}
		}
		return nil
	default:
		return &FieldError{path + ".type", `must be "group" or "rule"`}
	}
}

func checkValue(kind fieldType, op string, value any) error {
	switch op {
	case "is_empty", "is_not_empty":
		if value != nil {
			return fmt.Errorf("%s takes no value", op)
		}
		return nil
	case "in", "not_in":
		list, ok := value.([]any)
		if !ok || len(list) == 0 {
			return fmt.Errorf("%s takes a non-empty list", op)
		}
		for _, v := range list {
			if err := checkScalar(kind, v); err != nil {
				return err
			}
		}
		return nil
	case "between":
		list, ok := value.([]any)
		if !ok || len(list) != 2 {
			return fmt.Errorf("between takes two values")
		}
		for _, v := range list {
			if err := checkScalar(kind, v); err != nil {
				return err
			}
		}
		return nil
	case "in_last", "not_in_last":
		if _, ok := days(value); !ok {
			return fmt.Errorf("%s takes a positive number of days", op)
		}
		return nil
	}
	return checkScalar(kind, value)
}

func checkScalar(kind fieldType, v any) error {
	switch kind {
	case typeString, typeStrings:
		if s, ok := v.(string); !ok || s == "" {
			return fmt.Errorf("takes a non-empty string")
		}
	case typeBool:
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("takes true or false")
		}
	case typeNumber:
		if _, ok := number(v); !ok {
			return fmt.Errorf("takes a number")
		}
	case typeDate:
		if _, ok := date(v); !ok {
			return fmt.Errorf("takes a date (YYYY-MM-DD) or an RFC 3339 time")
		}
	}
	return nil
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	}
	return 0, false
}

func days(v any) (time.Duration, bool) {
	n, ok := number(v)
	if !ok || n <= 0 || n > 36500 {
		return 0, false
	}
	return time.Duration(n * float64(24*time.Hour)), true
}

func date(v any) (time.Time, bool) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return t, true
	}
	t, err := time.Parse(time.RFC3339, s)
	return t.UTC(), err == nil
}

// Match evaluates a validated filter against one candidate at now. A nil
// filter and an empty group match; an empty "any" group matches nothing.
func Match(node *model.FilterNode, v Values, now time.Time) bool {
	if node == nil {
		return true
	}
	return match(node, v, now)
}

func match(n *model.FilterNode, v Values, now time.Time) bool {
	if n.Type == "group" {
		if len(n.Children) == 0 {
			return n.Match == "all"
		}
		for i := range n.Children {
			ok := match(&n.Children[i], v, now)
			if n.Match == "any" && ok {
				return true
			}
			if n.Match == "all" && !ok {
				return false
			}
		}
		return n.Match == "all"
	}
	switch fields[n.Field] {
	case typeString:
		value, present := v.Strings[n.Field]
		return matchString(n.Operator, value, present, n.Value)
	case typeStrings:
		return matchSet(n.Operator, v.Sets[n.Field], n.Value)
	case typeBool:
		want, _ := n.Value.(bool)
		value := v.Bools[n.Field]
		return (n.Operator == "is") == (value == want)
	case typeNumber:
		value, present := v.Numbers[n.Field]
		return matchNumber(n.Operator, value, present, n.Value)
	case typeDate:
		value, present := v.Dates[n.Field]
		return matchDate(n.Operator, value, present, n.Value, now)
	}
	return false
}

func matchString(op, value string, present bool, arg any) bool {
	fold := strings.ToLower
	switch op {
	case "is_not", "not_in", "not_contains":
		if !present {
			return true
		}
	default:
		if !present {
			return false
		}
	}
	s, _ := arg.(string)
	switch op {
	case "is":
		return strings.EqualFold(value, s)
	case "is_not":
		return !strings.EqualFold(value, s)
	case "contains":
		return strings.Contains(fold(value), fold(s))
	case "not_contains":
		return !strings.Contains(fold(value), fold(s))
	case "starts_with":
		return strings.HasPrefix(fold(value), fold(s))
	case "ends_with":
		return strings.HasSuffix(fold(value), fold(s))
	case "in", "not_in":
		list, _ := arg.([]any)
		found := slices.ContainsFunc(list, func(x any) bool { t, _ := x.(string); return strings.EqualFold(t, value) })
		return found == (op == "in")
	}
	return false
}

func matchSet(op string, values []string, arg any) bool {
	switch op {
	case "is_empty":
		return len(values) == 0
	case "is_not_empty":
		return len(values) > 0
	}
	s, _ := arg.(string)
	found := slices.ContainsFunc(values, func(x string) bool { return strings.EqualFold(x, s) })
	return found == (op == "contains")
}

func matchNumber(op string, value float64, present bool, arg any) bool {
	if !present {
		return op == "neq" || op == "not_in"
	}
	switch op {
	case "between":
		list, _ := arg.([]any)
		lo, _ := number(list[0])
		hi, _ := number(list[1])
		return value >= min(lo, hi) && value <= max(lo, hi)
	case "in", "not_in":
		list, _ := arg.([]any)
		found := slices.ContainsFunc(list, func(x any) bool { n, _ := number(x); return n == value })
		return found == (op == "in")
	}
	n, _ := number(arg)
	switch op {
	case "eq":
		return value == n
	case "neq":
		return value != n
	case "gt":
		return value > n
	case "gte":
		return value >= n
	case "lt":
		return value < n
	case "lte":
		return value <= n
	}
	return false
}

func matchDate(op string, value time.Time, present bool, arg any, now time.Time) bool {
	switch op {
	case "is_empty":
		return !present
	case "is_not_empty":
		return present
	case "not_in_last":
		if !present {
			return true
		}
	}
	if !present {
		return false
	}
	switch op {
	case "before":
		t, _ := date(arg)
		return value.Before(t)
	case "after":
		t, _ := date(arg)
		return value.After(t)
	case "in_last":
		d, _ := days(arg)
		return !value.Before(now.Add(-d)) && !value.After(now)
	case "not_in_last":
		d, _ := days(arg)
		return value.Before(now.Add(-d))
	case "between":
		list, _ := arg.([]any)
		a, _ := date(list[0])
		b, _ := date(list[1])
		if b.Before(a) {
			a, b = b, a
		}
		return !value.Before(a) && !value.After(b)
	}
	return false
}
