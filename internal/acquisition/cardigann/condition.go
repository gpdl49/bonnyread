package cardigann

import (
	"regexp"
	"strings"
)

const queryNamePattern = `[A-Za-z_][A-Za-z0-9_]*`
const scalarPattern = `(?:\.Keywords|\.Query\.` + queryNamePattern + `)`

var (
	truthTest      = regexp.MustCompile(`^` + scalarPattern + `$`)
	comparisonTest = regexp.MustCompile(`^(eq|ne)[ \t]+(` + scalarPattern + `)[ \t]+"([^"\\{}\r\n]*)"$`)
)

type condition struct {
	scalar   string
	operator string
	value    string
}

func parseCondition(expr string) (condition, error) {
	if truthTest.MatchString(expr) {
		return condition{scalar: expr}, nil
	}
	if m := comparisonTest.FindStringSubmatch(expr); m != nil {
		return condition{scalar: m[2], operator: m[1], value: m[3]}, nil
	}
	return condition{}, ErrAction
}

func (c condition) matches(v SearchValues) bool {
	value := v.Keywords
	if key, ok := strings.CutPrefix(c.scalar, ".Query."); ok {
		value = v.Query[key]
	}
	switch c.operator {
	case "eq":
		return value == c.value
	case "ne":
		return value != c.value
	default:
		return value != ""
	}
}
