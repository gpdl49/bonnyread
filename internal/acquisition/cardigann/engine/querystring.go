package engine

import (
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The querystring field filter follows Prowlarr's
// ParseUtil.GetArgumentFromQueryString at v3.1.0.5799: the value after the
// first '?' and before the next '#' is parsed with ASP.NET Core's
// QueryHelpers.ParseQuery, and the first value of the named parameter is
// returned. Parameter names match with OrdinalIgnoreCase. A value without
// '?' (IndexOutOfRangeException) or without the parameter
// (KeyNotFoundException) throws. Parameter names fold ASCII letters only;
// see matchParamName.

var (
	// errFilterThrows is a filter failure that Cardigann raises as an
	// exception for the field.
	errFilterThrows = errors.New("filter threw")
	// errQueryUnsupported marks percent escapes that decode to invalid
	// UTF-8, which Uri.UnescapeDataString keeps partly escaped.
	errQueryUnsupported = errors.New("unsupported query string")
	// errEncodingUnsupported marks URL coding outside UTF-8.
	errEncodingUnsupported = errors.New("unsupported encoding")
)

func queryArgument(value, name string) (string, error) {
	_, query, ok := strings.Cut(value, "?")
	if !ok {
		return "", errFilterThrows
	}
	query, _, _ = strings.Cut(query, "#")
	// QueryStringEnumerable skips one leading '?'. ParseQuery decodes every
	// segment before the lookup, so a bad escape anywhere fails.
	query = strings.TrimPrefix(query, "?")
	result, found := "", false
	for segment := range strings.SplitSeq(query, "&") {
		if segment == "" {
			continue
		}
		rawName, rawValue, _ := strings.Cut(segment, "=")
		decodedName, err := unescapeQuery(rawName)
		if err != nil {
			return "", err
		}
		decodedValue, err := unescapeQuery(rawValue)
		if err != nil {
			return "", err
		}
		if found {
			continue
		}
		switch matchParamName(decodedName, name) {
		case nameMatches:
			result, found = decodedValue, true
		case nameUncertain:
			return "", errQueryUnsupported
		}
	}
	if !found {
		return "", errFilterThrows
	}
	return result, nil
}

// unescapeQuery replaces '+' with a space and then applies
// Uri.UnescapeDataString: a '%' followed by two hex digits is decoded as a
// UTF-8 byte and any other '%' is kept.
func unescapeQuery(s string) (string, error) {
	s = strings.ReplaceAll(s, "+", " ")
	if !strings.Contains(s, "%") {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b.WriteByte(unhex(s[i+1])<<4 | unhex(s[i+2]))
			i += 2
			continue
		}
		b.WriteByte(s[i])
	}
	out := b.String()
	if !utf8.ValidString(out) {
		return "", errQueryUnsupported
	}
	return out, nil
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c <= 'F':
		return c - 'A' + 10
	}
	return c - 'a' + 10
}

type nameMatch int

const (
	nameDiffers nameMatch = iota
	nameMatches
	nameUncertain
)

// matchParamName compares parameter names as .NET's OrdinalIgnoreCase
// does for ASCII letters. Names that differ outside ASCII but share a
// Unicode simple uppercase mapping, such as U+0131 and I, depend on .NET's
// casing table and are reported as uncertain rather than guessed.
func matchParamName(a, b string) nameMatch {
	uncertain := false
	for a != "" && b != "" {
		ra, na := utf8.DecodeRuneInString(a)
		rb, nb := utf8.DecodeRuneInString(b)
		if ra != rb {
			if unicode.ToUpper(ra) != unicode.ToUpper(rb) {
				return nameDiffers
			}
			uncertain = uncertain || ra >= utf8.RuneSelf || rb >= utf8.RuneSelf
		}
		a, b = a[na:], b[nb:]
	}
	switch {
	case a != "" || b != "":
		return nameDiffers
	case uncertain:
		return nameUncertain
	}
	return nameMatches
}
