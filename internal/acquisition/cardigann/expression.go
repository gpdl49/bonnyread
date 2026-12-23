package cardigann

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

var scalarName = regexp.MustCompile(`^\.(Query|Config|Result)\.([A-Za-z0-9_][A-Za-z0-9_-]*)$`)

type expression struct {
	token string
	value string
	args  []expression
}

func parseExpression(source string) (expression, error) {
	p := expressionParser{rest: source}
	expr, err := p.parse(0)
	if err != nil {
		return expression{}, err
	}
	if p.next() != "" {
		return expression{}, ErrAction
	}
	return expr, nil
}

type expressionParser struct{ rest string }

func (p *expressionParser) next() string {
	p.rest = strings.TrimLeft(p.rest, " \t")
	if p.rest == "" {
		return ""
	}
	end := 1
	switch p.rest[0] {
	case '"':
		i := strings.IndexByte(p.rest[1:], '"')
		if i >= 0 {
			end = i + 2
		}
	case '(', ')':
	default:
		end = strings.IndexAny(p.rest, " \t()")
		if end < 0 {
			end = len(p.rest)
		}
	}
	token := p.rest[:end]
	p.rest = p.rest[end:]
	return token
}

func (p *expressionParser) parse(depth int) (expression, error) {
	if depth > MaxNesting {
		return expression{}, ErrLimit
	}
	token := p.next()
	switch token {
	case "(":
		expr, err := p.parse(depth + 1)
		if err == nil && p.next() != ")" {
			err = ErrAction
		}
		return expr, err
	case "and", "or", "eq", "ne":
		expr := expression{token: token}
		for {
			bookmark := p.rest
			next := p.next()
			p.rest = bookmark
			if next == "" || next == ")" {
				break
			}
			arg, err := p.parse(depth + 1)
			if err != nil {
				return expression{}, err
			}
			expr.args = append(expr.args, arg)
		}
		if len(expr.args) < 2 || ((token == "eq" || token == "ne") && len(expr.args) != 2) {
			return expression{}, ErrAction
		}
		return expr, nil
	case ".", ".Keywords", ".True", ".False", ".Today.Year", ".Categories":
		return expression{token: token}, nil
	}
	if name := scalarName.FindStringSubmatch(token); name != nil {
		return expression{token: name[1], value: name[2]}, nil
	}
	if len(token) >= 2 && token[0] == '"' && !strings.ContainsAny(token[1:len(token)-1], "\\{}\r\n") {
		return expression{value: token[1 : len(token)-1]}, nil
	}
	return expression{}, ErrAction
}

func (e expression) evaluate(v SearchValues, current string) string {
	switch e.token {
	case "and", "or":
		var value string
		for _, arg := range e.args {
			value = arg.evaluate(v, current)
			if (e.token == "and" && value == "") || (e.token == "or" && value != "") {
				break
			}
		}
		return value
	case "eq", "ne":
		equal := e.args[0].evaluate(v, current) == e.args[1].evaluate(v, current)
		if equal == (e.token == "eq") {
			return "True"
		}
	case ".":
		return current
	case ".Keywords":
		return v.Keywords
	case ".True":
		return "True"
	case ".Categories":
		if len(v.Categories) != 0 {
			return "True"
		}
	case ".Today.Year":
		if !v.Today.IsZero() {
			year := v.Today.Year()
			if v.Today.Month() == time.January {
				year--
			}
			return strconv.Itoa(year)
		}
	case "Query":
		return v.Query[e.value]
	case "Config":
		return v.Config[e.value]
	case "Result":
		return v.Result[e.value]
	case "":
		return e.value
	}
	return ""
}
