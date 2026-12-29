package cardigann

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

var scalarName = regexp.MustCompile(`^\.(Query|Config|Result)\.([A-Za-z0-9_][A-Za-z0-9_-]*)$`)

var downloadQueryName = regexp.MustCompile(`^\.DownloadUri\.Query\.([A-Za-z0-9_][A-Za-z0-9_-]*)$`)

const maxExpressionDepth = 12

type expression struct {
	token       string
	value       string
	args        []expression
	replacement *dotnetregex.Replacement
}

func parseExpression(source string) (expression, error) {
	p := expressionParser{rest: source}
	expr, err := p.parse(0)
	if err != nil {
		return expression{}, err
	}
	switch p.next() {
	case "":
	case ")":
		return expression{}, ErrSyntax
	default:
		return expression{}, ErrAction
	}
	return expr, nil
}

type expressionParser struct {
	rest string
	open int // parenthesised groups not yet closed
}

func (p *expressionParser) next() string {
	p.rest = strings.TrimLeft(p.rest, " \t")
	if p.rest == "" {
		return ""
	}
	end := 1
	switch p.rest[0] {
	case '"':
		for i := 1; i < len(p.rest); i++ {
			switch p.rest[i] {
			case '\\':
				i++
			case '"':
				end = i + 1
			}
			if end > 1 {
				break
			}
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
	if depth > maxExpressionDepth {
		return expression{}, ErrLimit
	}
	token := p.next()
	switch token {
	case "(":
		p.open++
		expr, err := p.parse(depth + 1)
		if err == nil && p.next() != ")" {
			err = ErrAction
		}
		p.open--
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
			// Jackett and Prowlarr rewrite logic functions with a regex
			// in which a variable operand may end in one ")". A single
			// unmatched ")" after an operand that ends in a variable is
			// therefore absorbed; 1337x relies on this with
			// "(eq .A .B))". A ")" after a string literal still fails, as
			// does one that would close an open group.
			bookmark = p.rest
			if p.open != 0 || !arg.endsInVariable() || p.next() != ")" {
				p.rest = bookmark
			}
		}
		if len(expr.args) < 2 || ((token == "eq" || token == "ne") && len(expr.args) != 2) {
			return expression{}, ErrAction
		}
		return expr, nil
	case "re_replace":
		input, err := p.parse(depth + 1)
		if err != nil {
			return expression{}, err
		}
		pattern, patternOK := quoted(p.next())
		replacement, replacementOK := quoted(p.next())
		if !patternOK || !replacementOK {
			return expression{}, ErrAction
		}
		compiled, err := dotnetregex.CompileReplacement(pattern, replacement)
		if err != nil {
			return expression{}, ErrRegex
		}
		return expression{token: token, args: []expression{input}, replacement: compiled}, nil
	case ".", ".Keywords", ".True", ".False", ".Today.Year", ".Categories", ".DownloadUri.AbsoluteUri", ".DownloadUri.AbsolutePath",
		".DownloadUri.PathAndQuery":
		return expression{token: token}, nil
	}
	if name := scalarName.FindStringSubmatch(token); name != nil {
		return expression{token: name[1], value: name[2]}, nil
	}
	if name := downloadQueryName.FindStringSubmatch(token); name != nil {
		return expression{token: ".DownloadUri.Query", value: name[1]}, nil
	}
	if value, ok := quoted(token); ok && !strings.ContainsAny(value, "\\{}") {
		return expression{value: value}, nil
	}
	return expression{}, ErrAction
}

// endsInVariable reports whether the last operand of e, read left to right,
// is a variable rather than a string literal or a re_replace call.
func (e expression) endsInVariable() bool {
	switch e.token {
	case "and", "or", "eq", "ne":
		return e.args[len(e.args)-1].endsInVariable()
	case "", "re_replace":
		return false
	}
	return true
}

func quoted(token string) (string, bool) {
	if len(token) < 2 || token[0] != '"' || token[len(token)-1] != '"' {
		return "", false
	}
	value := token[1 : len(token)-1]
	return value, !strings.ContainsAny(value, "\r\n")
}

type evaluation struct {
	SearchValues
	maxInputBytes int
	err           error
	deadline      time.Time
	regexDeadline time.Time
	download      *url.URL
	downloadQuery url.Values
}

func (e expression) evaluate(v *evaluation, current string) string {
	if v.err != nil {
		return ""
	}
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
	case "re_replace":
		input := e.args[0].evaluate(v, current)
		if v.err != nil {
			return ""
		}
		if v.regexDeadline.IsZero() {
			v.regexDeadline = time.Now().Add(250 * time.Millisecond)
			if !v.deadline.IsZero() && v.deadline.Before(v.regexDeadline) {
				v.regexDeadline = v.deadline
			}
		}
		value, err := e.replacement.Replace(input, MaxOutputBytes, v.regexDeadline)
		v.err = err
		if err == dotnetregex.ErrReplaceLimit {
			v.err = ErrLimit
		}
		return value
	case ".DownloadUri.AbsoluteUri", ".DownloadUri.AbsolutePath", ".DownloadUri.PathAndQuery", ".DownloadUri.Query":
		return v.bounded(v.downloadValue(e.token, e.value))
	case ".":
		return v.bounded(current)
	case ".Keywords":
		return v.bounded(v.Keywords)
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
		return v.bounded(v.Query[e.value])
	case "Config":
		return v.bounded(v.Config[e.value])
	case "Result":
		return v.bounded(v.Result[e.value])
	case "":
		return e.value
	}
	return ""
}

func (v *evaluation) bounded(value string) string {
	if v.maxInputBytes > 0 && len(value) > v.maxInputBytes {
		v.err = ErrLimit
		return ""
	}
	return value
}

func (v *evaluation) downloadValue(token, key string) string {
	if v.DownloadURI == "" {
		return ""
	}
	if v.download == nil {
		if len(v.DownloadURI) > MaxOutputBytes {
			v.err = ErrLimit
			return ""
		}
		u, err := url.Parse(v.DownloadURI)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			v.err = ErrDownloadURI
			return ""
		}
		if u.Path == "" {
			u.Path = "/"
		}
		v.download = u
	}
	switch token {
	case ".DownloadUri.AbsoluteUri":
		return v.download.String()
	case ".DownloadUri.AbsolutePath":
		return v.download.EscapedPath()
	case ".DownloadUri.PathAndQuery":
		// .NET Uri.PathAndQuery: the absolute path, then "?" and the query
		// when one is present.
		if v.download.RawQuery == "" && !v.download.ForceQuery {
			return v.download.EscapedPath()
		}
		return v.download.EscapedPath() + "?" + v.download.RawQuery
	default:
		if v.downloadQuery == nil {
			query, err := url.ParseQuery(v.download.RawQuery)
			if err != nil {
				v.err = ErrDownloadURI
				return ""
			}
			v.downloadQuery = query
		}
		return v.downloadQuery.Get(key)
	}
}
