package naming

import "strings"

type segmentKind int

const (
	segLiteral   segmentKind = iota
	segEscape                // "{{" or "}}"; text is the single brace
	segStray                 // a brace that is neither a token nor an escape
	segSeparator             // "/"
	segToken
)

type segment struct {
	kind   segmentKind
	offset int
	// text is the literal text, the brace, or the token's template text.
	text string

	prefix, name, args, suffix string
	hasArgs                    bool
}

// parse splits a template into segments. It never fails: anything that is not
// a token, an escape or a separator is literal text or a stray brace.
func parse(template string) []segment {
	var segments []segment
	literalStart := -1
	flush := func(end int) {
		if literalStart >= 0 {
			segments = append(segments, segment{kind: segLiteral, offset: literalStart, text: template[literalStart:end]})
			literalStart = -1
		}
	}
	for i := 0; i < len(template); {
		switch c := template[i]; c {
		case '/':
			flush(i)
			segments = append(segments, segment{kind: segSeparator, offset: i, text: "/"})
			i++
		case '{', '}':
			flush(i)
			if c == '{' {
				if token, end, ok := matchToken(template, i); ok {
					segments = append(segments, token)
					i = end
					continue
				}
			}
			if i+1 < len(template) && template[i+1] == c {
				segments = append(segments, segment{kind: segEscape, offset: i, text: string(c)})
				i += 2
				continue
			}
			segments = append(segments, segment{kind: segStray, offset: i, text: string(c)})
			i++
		default:
			if literalStart < 0 {
				literalStart = i
			}
			i++
		}
	}
	flush(len(template))
	return segments
}

// matchToken matches the token production at template[start], which is "{".
func matchToken(template string, start int) (segment, int, bool) {
	at := func(i int) byte {
		if i < len(template) {
			return template[i]
		}
		return 0
	}
	i := start + 1
	prefixStart := i
	for isSeparator(at(i)) || at(i) == '[' || at(i) == '(' {
		i++
	}
	nameStart := i
	for isAlnum(at(i)) {
		i++
	}
	if i == nameStart {
		return segment{}, 0, false
	}
	for isSeparator(at(i)) && isAlnum(at(i+1)) {
		i++
		for isAlnum(at(i)) {
			i++
		}
	}
	nameEnd := i
	token := segment{
		kind:   segToken,
		offset: start,
		prefix: template[prefixStart:nameStart],
		name:   template[nameStart:nameEnd],
	}
	if at(i) == ':' {
		argsStart := i + 1
		end := argsStart
		for isArgChar(at(end)) {
			end++
		}
		for end > argsStart && (template[end-1] == ' ' || template[end-1] == '-') {
			end--
		}
		if end == argsStart {
			return segment{}, 0, false
		}
		token.args, token.hasArgs = template[argsStart:end], true
		i = end
	}
	suffixStart := i
	for isSeparator(at(i)) || at(i) == ']' || at(i) == ')' {
		i++
	}
	if at(i) != '}' {
		return segment{}, 0, false
	}
	token.suffix = template[suffixStart:i]
	token.text = template[start : i+1]
	return token, i + 1, true
}

func isSeparator(c byte) bool { return c == ' ' || c == '.' || c == '-' || c == '_' }

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isArgChar(c byte) bool {
	return isAlnum(c) || c == ' ' || c == ',' || c == '+' || c == '-'
}

// canonical is the lookup key of a token name: case-folded, separators removed.
func canonical(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if c := name[i]; !isSeparator(c) {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			b.WriteByte(c)
		}
	}
	return b.String()
}

// nameSeparator returns the first separator in a token name, or 0.
func nameSeparator(name string) byte {
	for i := 0; i < len(name); i++ {
		if isSeparator(name[i]) {
			return name[i]
		}
	}
	return 0
}

type letterCase int

const (
	caseKeep letterCase = iota
	caseLower
	caseUpper
)

func nameCase(name string) letterCase {
	lower, upper := false, false
	for i := 0; i < len(name); i++ {
		switch c := name[i]; {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		}
	}
	switch {
	case lower && !upper:
		return caseLower
	case upper && !lower:
		return caseUpper
	}
	return caseKeep
}
