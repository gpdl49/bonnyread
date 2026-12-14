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
	// wrapper is the opening of a wrapper, "{tmdb-" in "{tmdb-{TmdbId}}";
	// text and offset are those of the inner token, which holds the closing
	// "}" in its suffix.
	wrapper string
}

// parse splits a template into segments. It never fails: anything that is not
// a token, an escape or a separator is literal text or a stray brace.
func parse(template string) []segment {
	var segments []segment
	m := newMatcher(template)
	literalStart := -1
	flush := func(end int) {
		if literalStart >= 0 {
			segments = append(segments, segment{kind: segLiteral, offset: literalStart, text: template[literalStart:end]})
			literalStart = -1
		}
	}
	for i := 0; i < len(template); {
		switch c := template[i]; c {
		case '/', '\\':
			// Radarr splits on both; Validate asks for "/".
			flush(i)
			segments = append(segments, segment{kind: segSeparator, offset: i, text: string(c)})
			i++
		case '{', '}':
			flush(i)
			if c == '{' {
				if token, end, ok := m.token(i); ok {
					segments = append(segments, token)
					i = end
					continue
				}
				if wrapper, end, ok := m.wrapper(i); ok {
					segments = append(segments, wrapper)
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

// matcher matches tokens and wrappers in one template. Prefix runs and the
// part of a token after its prefix are worked out once per position, so that
// a template such as "{{{{..." is parsed in linear time.
type matcher struct {
	template string
	// prefixEnd[i] is the end of the run of prefix characters starting at i.
	prefixEnd []int
	tails     map[int]tokenTail
	wrappers  map[int]wrapperTail
}

// tokenTail is a token from its name on.
type tokenTail struct {
	ok                          bool
	nameEnd, argsStart, argsEnd int
	hasArgs                     bool
	suffixStart, end            int // end is the index of the closing "}"
}

// wrapperTail is a wrapper from its label on.
type wrapperTail struct {
	ok    bool
	dash  int // index of the "-" after the label
	token segment
	end   int
}

func newMatcher(template string) *matcher {
	m := &matcher{template: template, prefixEnd: make([]int, len(template)+2),
		tails: map[int]tokenTail{}, wrappers: map[int]wrapperTail{}}
	m.prefixEnd[len(template)], m.prefixEnd[len(template)+1] = len(template), len(template)
	for i := len(template) - 1; i >= 0; i-- {
		m.prefixEnd[i] = i
		if c := template[i]; isSeparator(c) || c == '[' || c == '(' || c == '{' {
			m.prefixEnd[i] = m.prefixEnd[i+1]
		}
	}
	return m
}

func (m *matcher) at(i int) byte {
	if i < len(m.template) {
		return m.template[i]
	}
	return 0
}

// token matches the token production at template[start], which is "{".
func (m *matcher) token(start int) (segment, int, bool) {
	nameStart := m.prefixEnd[start+1]
	tail, seen := m.tails[nameStart]
	if !seen {
		tail = m.tail(nameStart)
		m.tails[nameStart] = tail
	}
	if !tail.ok {
		return segment{}, 0, false
	}
	token := segment{
		kind:    segToken,
		offset:  start,
		text:    m.template[start : tail.end+1],
		prefix:  m.template[start+1 : nameStart],
		name:    m.template[nameStart:tail.nameEnd],
		hasArgs: tail.hasArgs,
		suffix:  m.template[tail.suffixStart:tail.end],
	}
	if tail.hasArgs {
		token.args = m.template[tail.argsStart:tail.argsEnd]
	}
	return token, tail.end + 1, true
}

func (m *matcher) tail(nameStart int) tokenTail {
	i := nameStart
	for isAlnum(m.at(i)) {
		i++
	}
	if i == nameStart {
		return tokenTail{}
	}
	for isSeparator(m.at(i)) && isAlnum(m.at(i+1)) {
		i++
		for isAlnum(m.at(i)) {
			i++
		}
	}
	tail := tokenTail{nameEnd: i}
	if m.at(i) == ':' {
		argsStart := i + 1
		end := argsStart
		for isArgChar(m.at(end)) {
			end++
		}
		for end > argsStart && (m.template[end-1] == ' ' || m.template[end-1] == '-') {
			end--
		}
		if end == argsStart {
			return tokenTail{}
		}
		tail.argsStart, tail.argsEnd, tail.hasArgs = argsStart, end, true
		i = end
	}
	// "}" is a suffix character too, so the token ends at the last "}" of
	// the run: "{{Edition Tags}}" has the suffix "}".
	tail.suffixStart = i
	for isSeparator(m.at(i)) || m.at(i) == ']' || m.at(i) == ')' || m.at(i) == '}' {
		i++
	}
	for i--; i >= tail.suffixStart && m.template[i] != '}'; i-- {
	}
	if i < tail.suffixStart {
		return tokenTail{}
	}
	tail.end, tail.ok = i, true
	return tail
}

// wrapper matches the wrapper production at template[start], which is "{":
// prefix characters, a label, "-" and a token whose suffix closes the wrapper,
// as in "{tmdb-{TmdbId}}". The opening goes into the token's wrapper field.
func (m *matcher) wrapper(start int) (segment, int, bool) {
	labelStart := m.prefixEnd[start+1]
	tail, seen := m.wrappers[labelStart]
	if !seen {
		i := labelStart
		for isAlnum(m.at(i)) {
			i++
		}
		if i > labelStart && m.at(i) == '-' && m.at(i+1) == '{' {
			if token, end, ok := m.token(i + 1); ok && strings.Contains(token.suffix, "}") {
				tail = wrapperTail{ok: true, dash: i, token: token, end: end}
			}
		}
		m.wrappers[labelStart] = tail
	}
	if !tail.ok {
		return segment{}, 0, false
	}
	token := tail.token
	token.wrapper = m.template[start : tail.dash+1]
	return token, tail.end, true
}

// matchToken matches a single token at template[start].
func matchToken(template string, start int) (segment, int, bool) {
	return newMatcher(template).token(start)
}

func isSeparator(c byte) bool { return c == ' ' || c == '.' || c == '-' || c == '_' }

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func isArgChar(c byte) bool {
	return isAlnum(c) || c == ' ' || c == ',' || c == '+' || c == '-' || c == '|'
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
