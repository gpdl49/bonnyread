package dotnetregex

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// minLiteral is the shortest literal worth a substring test.
const minLiteral = 2

// mandatoryLiteral returns the longest case-folded literal that every match
// of the normalised pattern must contain, or "" (EVL-047).
//
// The scan is conservative: it reads only plain characters and escaped
// punctuation in sequences that must match, and ends a literal at any
// construct it does not model. Any alternation discards the literals of its
// sequence. Patterns using IgnorePatternWhitespace get no prefilter. Finding
// a shorter literal than possible is safe; claiming a literal a match can
// lack is not, so every doubt yields "".
func mandatoryLiteral(pattern string) string {
	s := scanner{pattern: pattern}
	runs, ok := s.sequence(0)
	if !ok || s.pos != len(pattern) {
		return ""
	}
	best := ""
	for _, run := range runs {
		if utf8.RuneCountInString(run) > utf8.RuneCountInString(best) {
			best = run
		}
	}
	if utf8.RuneCountInString(best) < minLiteral {
		return ""
	}
	return Fold(best)
}

type scanner struct {
	pattern string
	pos     int
}

// atom describes the last element of a sequence so a quantifier can adjust
// the collected literals.
type atom int

const (
	atomNone    atom = iota // nothing, or a construct that is not literal
	atomLiteral             // one character appended to the current run
	atomGroup               // a group whose runs were appended to the result
)

// sequence scans until an unmatched ')' or the end and returns the literal
// runs that every match of this sequence contains. ok is false when the
// scanner cannot vouch for the pattern.
func (s *scanner) sequence(depth int) (runs []string, ok bool) {
	var current []rune
	var collected []string
	last, groupRuns := atomNone, 0
	alternation := false
	flush := func() {
		if len(current) > 0 {
			collected = append(collected, string(current))
			current = current[:0]
		}
	}
	for s.pos < len(s.pattern) {
		c, width := utf8.DecodeRuneInString(s.pattern[s.pos:])
		switch c {
		case ')':
			if depth == 0 {
				return nil, false
			}
			flush()
			if alternation {
				return nil, true
			}
			return collected, true
		case '|':
			s.pos++
			flush()
			alternation, last = true, atomNone
		case '\\':
			literal, isLiteral, valid := s.escape()
			if !valid {
				return nil, false
			}
			if isLiteral {
				current = append(current, literal)
				last = atomLiteral
			} else {
				flush()
				last = atomNone
			}
		case '[':
			if !s.class() {
				return nil, false
			}
			flush()
			last = atomNone
		case '(':
			flush()
			inner, literalGroup, valid := s.group(depth)
			if !valid {
				return nil, false
			}
			if literalGroup {
				collected = append(collected, inner...)
				last, groupRuns = atomGroup, len(inner)
			} else {
				last = atomNone
			}
		case '*', '+', '?', '{':
			minimum, quantifier, valid := s.quantifier()
			if !valid {
				return nil, false
			}
			if !quantifier {
				// A brace that does not start a quantifier is a literal.
				current = append(current, c)
				s.pos += width
				last = atomLiteral
				continue
			}
			switch last {
			case atomLiteral:
				repeated := current[len(current)-1]
				current = current[:len(current)-1]
				if minimum > 0 {
					current = append(current, repeated)
				}
				flush()
			case atomGroup:
				if minimum == 0 {
					collected = collected[:len(collected)-groupRuns]
				}
			}
			last = atomNone
		case '.', '^', '$':
			s.pos++
			flush()
			last = atomNone
		default:
			s.pos += width
			current = append(current, c)
			last = atomLiteral
		}
	}
	if depth != 0 {
		return nil, false
	}
	flush()
	if alternation {
		return nil, true
	}
	return collected, true
}

// escape consumes an escape. It reports a literal rune for escaped
// punctuation and isLiteral=false for classes, anchors, back-references and
// character codes, which this scanner does not decode.
func (s *scanner) escape() (literal rune, isLiteral, valid bool) {
	s.pos++ // backslash
	if s.pos >= len(s.pattern) {
		return 0, false, false
	}
	c, width := utf8.DecodeRuneInString(s.pattern[s.pos:])
	s.pos += width
	switch {
	case c == 'p' || c == 'P':
		return 0, false, s.skipPast('{', '}')
	case c == 'k':
		if s.pos < len(s.pattern) && s.pattern[s.pos] == '<' {
			return 0, false, s.skipPast('<', '>')
		}
		if s.pos < len(s.pattern) && s.pattern[s.pos] == '\'' {
			return 0, false, s.skipPast('\'', '\'')
		}
		return 0, false, false
	case (c == '\'' || c == '<') && s.backreferenceName(c):
		// .NET also reads \'name' and \<name> (without k) as
		// backreferences when a name or number and the closing delimiter
		// follow; otherwise the escape is a literal quote or angle bracket.
		return 0, false, true
	case c == 'x':
		if s.pos < len(s.pattern) && s.pattern[s.pos] == '{' {
			return 0, false, s.skipPast('{', '}')
		}
		return 0, false, s.skipHex(2)
	case c == 'u':
		return 0, false, s.skipHex(4)
	case c == 'c':
		if s.pos >= len(s.pattern) {
			return 0, false, false
		}
		s.pos++
		return 0, false, true
	case c >= '0' && c <= '9':
		for s.pos < len(s.pattern) && s.pattern[s.pos] >= '0' && s.pattern[s.pos] <= '9' {
			s.pos++
		}
		return 0, false, true
	case c < utf8.RuneSelf && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'):
		// \d, \w, \s, \b, \A, \t, \n and other letter escapes.
		return 0, false, true
	case c == '\n' || c == '\r':
		return 0, false, false
	default:
		return c, true, true
	}
}

func (s *scanner) skipPast(open, close byte) bool {
	if s.pos >= len(s.pattern) || s.pattern[s.pos] != open {
		return false
	}
	end := strings.IndexByte(s.pattern[s.pos+1:], close)
	if end < 0 {
		return false
	}
	s.pos += end + 2
	return true
}

func (s *scanner) skipHex(count int) bool {
	for range count {
		if s.pos >= len(s.pattern) || !isHex(s.pattern[s.pos]) {
			return false
		}
		s.pos++
	}
	return true
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// class consumes a character class, including .NET subtraction
// ([a-z-[aeiou]]). An unescaped "[:" inside a class makes .NET scan a
// POSIX-style [:name:] that can absorb a ']' ([A[::]0] is one class), so the
// scanner cannot place the class end and gives up.
func (s *scanner) class() bool {
	s.pos++ // [
	if s.pos < len(s.pattern) && s.pattern[s.pos] == '^' {
		s.pos++
	}
	if s.pos < len(s.pattern) && s.pattern[s.pos] == ']' {
		s.pos++ // a leading ] is a member
	}
	for s.pos < len(s.pattern) {
		switch s.pattern[s.pos] {
		case '\\':
			s.pos += 2
		case '[':
			if s.pos+1 < len(s.pattern) && s.pattern[s.pos+1] == ':' {
				return false
			}
			if s.pos > 0 && s.pattern[s.pos-1] == '-' {
				if !s.class() {
					return false
				}
				continue
			}
			s.pos++
		case ']':
			s.pos++
			return true
		default:
			s.pos++
		}
	}
	return false
}

// group consumes a parenthesised construct. Plain, named and atomic groups
// contribute their mandatory literals; lookarounds, conditionals, comments,
// balancing groups and inline options do not.
func (s *scanner) group(depth int) (runs []string, literalGroup, valid bool) {
	s.pos++ // (
	rest := s.pattern[s.pos:]
	contributes := true
	switch {
	case !strings.HasPrefix(rest, "?"):
	case strings.HasPrefix(rest, "?#"):
		end := strings.IndexByte(rest, ')')
		if end < 0 {
			return nil, false, false
		}
		s.pos += end + 1
		return nil, false, true
	case strings.HasPrefix(rest, "?:"), strings.HasPrefix(rest, "?>"):
		s.pos += 2
	case strings.HasPrefix(rest, "?="), strings.HasPrefix(rest, "?!"),
		strings.HasPrefix(rest, "?<="), strings.HasPrefix(rest, "?<!"),
		strings.HasPrefix(rest, "?("):
		contributes = false
		s.pos++
	case strings.HasPrefix(rest, "?<"), strings.HasPrefix(rest, "?'"):
		close := byte('>')
		if rest[1] == '\'' {
			close = '\''
		}
		end := strings.IndexByte(rest[2:], close)
		if end < 0 {
			return nil, false, false
		}
		name := rest[2 : 2+end]
		if strings.ContainsRune(name, '-') {
			contributes = false // balancing group
		}
		s.pos += end + 3
	default:
		// Inline options: (?imnsx-imnsx) or (?imnsx-imnsx:...).
		end := strings.IndexAny(rest, ":)")
		if end < 0 {
			return nil, false, false
		}
		flags := rest[1:end]
		if strings.Trim(flags, "imnsx-") != "" || strings.ContainsRune(flags, 'x') {
			return nil, false, false
		}
		s.pos += end + 1
		if rest[end] == ')' {
			return nil, false, true
		}
	}
	inner, valid := s.sequence(depth + 1)
	if !valid || s.pos >= len(s.pattern) || s.pattern[s.pos] != ')' {
		return nil, false, false
	}
	s.pos++
	if !contributes {
		return nil, false, true
	}
	return inner, true, true
}

// quantifier consumes *, +, ?, {n}, {n,} or {n,m} and an optional lazy ?.
// A '{' that does not form a quantifier is reported as quantifier=false and
// left unconsumed, as in .NET.
func (s *scanner) quantifier() (minimum int, quantifier, valid bool) {
	switch s.pattern[s.pos] {
	case '*', '?':
		s.pos++
	case '+':
		s.pos++
		minimum = 1
	case '{':
		end := strings.IndexByte(s.pattern[s.pos:], '}')
		if end < 0 {
			return 0, false, true
		}
		body := s.pattern[s.pos+1 : s.pos+end]
		lower, _, _ := strings.Cut(body, ",")
		if lower == "" || strings.Trim(lower, "0123456789") != "" {
			return 0, false, true
		}
		if upper := body[len(lower):]; upper != "" && strings.Trim(upper[1:], "0123456789") != "" {
			return 0, false, true
		}
		for _, digit := range lower {
			minimum = min(minimum*10+int(digit-'0'), 1<<20)
		}
		s.pos += end + 1
	}
	if s.pos < len(s.pattern) && s.pattern[s.pos] == '?' {
		s.pos++
	}
	return minimum, true, true
}

// backreferenceName consumes the name or number and closing delimiter of a
// \'name' or \<name> backreference that starts at s.pos, and reports
// whether there was one. It consumes nothing otherwise.
func (s *scanner) backreferenceName(open rune) bool {
	closing := byte('\'')
	if open == '<' {
		closing = '>'
	}
	end := s.pos
	for end < len(s.pattern) {
		c, width := utf8.DecodeRuneInString(s.pattern[end:])
		if c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c) {
			break
		}
		end += width
	}
	if end == s.pos || end >= len(s.pattern) || s.pattern[end] != closing {
		return false
	}
	s.pos = end + 1
	return true
}
