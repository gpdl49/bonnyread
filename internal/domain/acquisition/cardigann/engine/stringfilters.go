package engine

import (
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"go.yaml.in/yaml/v4"
	"golang.org/x/net/html"
	"golang.org/x/text/unicode/norm"
)

// The append and replace field filters follow CardigannBase.ApplyFilters in
// Prowlarr v3.1.0.5799:
//
//	replace: data = data.Replace((string)Args[0], ApplyGoTemplateText((string)Args[1], variables))
//	append:  data += ApplyGoTemplateText((string)Args, variables)
//
// String.Replace(string, string) is ordinal and throws for an empty
// oldValue. ApplyGoTemplateText returns text without "{{" unchanged, so
// such arguments are literal. Templated arguments render with the row's
// .Result values so far.

// The other string filters follow the same function:
//
//	prepend:   data = ApplyGoTemplateText((string)Args, variables) + data
//	split:     parts = data.Split(Args[0][0]); a negative int.Parse(Args[1])
//	           counts from the end; an index out of range throws
//	trim:      data.Trim(Args[0]) with arguments, else data.Trim()
//	tolower, toupper: invariant casing
//	urlencode, urldecode: WebUtility over the site encoding's bytes
//	htmldecode: WebUtility.HtmlDecode
//	diacritics: "replace" drops non-spacing marks between NFD and NFC
//	validate:  the distinct words of the argument list, in its order, that
//	           also occur in data, lowercased and joined with ", "; it is not
//	           a regex (ACQ-033)

// stringFilter is a compiled non-regex string filter.
type stringFilter struct {
	name string
	from string // replace: literal oldValue; split, trim: separator or cutset
	// text is the literal append or prepend text, replacement or validate
	// list; tmpl renders it when it is templated.
	text  string
	tmpl  *cardigann.Template
	index int // split
	// space marks a trim without arguments.
	space bool
	// legacy marks a definition whose site encoding is not UTF-8.
	legacy bool
}

// filterTemplateError wraps a template failure while rendering a filter
// argument, reported as field-<kind>.
type filterTemplateError struct{ err error }

func (e *filterTemplateError) Error() string { return "filter template: " + e.err.Error() }
func (e *filterTemplateError) Unwrap() error { return e.err }

// stringArg reads one filter argument scalar. YamlDotNet reads scalars into
// a dynamic as their source text, so numbers and booleans stay verbatim.
func stringArg(node *yaml.Node) (string, bool) {
	if !inputScalar(node) || len(node.Value) > maxFilterRegexArgBytes {
		return "", false
	}
	return node.Value, true
}

// bmpHead is the first character of a .NET string argument. A character
// outside the BMP is two UTF-16 units there and is not supported.
func bmpHead(s string) (string, bool) {
	if s == "" {
		return "", true
	}
	r, _ := utf8.DecodeRuneInString(s)
	return string(r), r <= 0xFFFF
}

func compileStringFilter(name string, args *yaml.Node) (releaseFilter, string) {
	f := stringFilter{name: name}
	unsupported := func() (releaseFilter, string) { return releaseFilter{}, "unsupported-filter" }
	pair := func() (first, second string, ok bool) {
		if args == nil || args.Kind != yaml.SequenceNode || len(args.Content) != 2 {
			return "", "", false
		}
		first, ok = stringArg(args.Content[0])
		if !ok {
			return "", "", false
		}
		second, ok = stringArg(args.Content[1])
		return first, second, ok
	}
	ok, templated := true, false
	switch name {
	case "append", "prepend":
		f.text, ok = stringArg(args)
		templated = true
	case "replace":
		f.from, f.text, ok = pair()
		templated = true
	case "split":
		var sep, position string
		if sep, position, ok = pair(); ok {
			// int.Parse allows surrounding white space and a sign.
			n, err := strconv.ParseInt(strings.TrimSpace(position), 10, 32)
			f.index = int(n)
			if f.from, ok = bmpHead(sep); err != nil {
				ok = false
			}
		}
	case "trim":
		if args == nil || args.Kind == yaml.ScalarNode && args.ShortTag() == "!!null" {
			f.space = true
		} else if f.from, ok = stringArg(args); ok {
			f.from, ok = bmpHead(f.from)
		}
	case "tolower", "toupper", "urlencode", "urldecode", "htmldecode":
		// Prowlarr ignores the arguments of these filters.
		ok = args == nil || scalarOrScalarList(args)
	case "diacritics":
		// Any other operation throws.
		f.text, ok = stringArg(args)
		ok = ok && f.text == "replace"
	case "validate":
		f.text, ok = stringArg(args)
	default:
		ok = false
	}
	if !ok {
		return unsupported()
	}
	if templated && strings.Contains(f.text, "{{") && strings.TrimSpace(f.text) != "" {
		tmpl, err := cardigann.Compile(f.text)
		if err != nil {
			return releaseFilter{}, "field-" + templateError(err)
		}
		f.tmpl = &tmpl
	}
	return releaseFilter{str: &f}, ""
}

func markLegacyEncoding(filters []releaseFilter) {
	for _, filter := range filters {
		if filter.str != nil {
			filter.str.legacy = true
		}
	}
}

// apply checks the result size, before allocating it where it can grow by
// more than a constant factor.
func (f *stringFilter) apply(value string, values cardigann.SearchValues) (string, error) {
	// String.Replace, sep[0] and cutset[0] throw for an empty string.
	if f.from == "" && (f.name == "replace" || f.name == "split" || f.name == "trim" && !f.space) {
		return "", errConversionThrows
	}
	text := f.text
	if f.tmpl != nil {
		rendered, err := f.tmpl.Render(values)
		if err != nil {
			return "", &filterTemplateError{err}
		}
		text = rendered
	}
	var result string
	switch f.name {
	case "append", "prepend":
		if len(text) > maxFilterValueBytes-len(value) {
			return "", dotnetregex.ErrReplaceLimit
		}
		if f.name == "prepend" {
			return text + value, nil
		}
		return value + text, nil
	case "replace":
		if growth := len(text) - len(f.from); growth > 0 {
			if n := strings.Count(value, f.from); n > 0 && n > (maxFilterValueBytes-len(value))/growth {
				return "", dotnetregex.ErrReplaceLimit
			}
		}
		return strings.ReplaceAll(value, f.from, text), nil
	case "split":
		parts := strings.Split(value, f.from)
		i := f.index
		if i < 0 {
			i += len(parts)
		}
		if i < 0 || i >= len(parts) {
			return "", errConversionThrows
		}
		result = parts[i]
	case "trim":
		if f.space {
			result = strings.TrimSpace(value)
		} else {
			result = strings.Trim(value, f.from)
		}
	case "tolower":
		result = lowerInvariant(value)
	case "toupper":
		// Invariant casing keeps the dotless i.
		result = strings.Map(func(r rune) rune {
			if r == '\u0131' {
				return r
			}
			return unicode.ToUpper(r)
		}, value)
	case "urlencode":
		if f.legacy && !isASCII(value) {
			return "", errEncodingUnsupported
		}
		result = urlEncode(value)
	case "urldecode":
		var err error
		if result, err = urlDecode(value); err != nil {
			return "", err
		}
		if f.legacy && (!isASCII(value) || !isASCII(result)) {
			return "", errEncodingUnsupported
		}
	case "htmldecode":
		result = htmlDecode(value)
	case "diacritics":
		result = removeDiacritics(value)
	case "validate":
		result = validateWords(text, value)
	}
	if len(result) > maxFilterValueBytes {
		return "", dotnetregex.ErrReplaceLimit
	}
	return result, nil
}

func isFilterTemplateError(err error) (string, bool) {
	var te *filterTemplateError
	if errors.As(err, &te) {
		return "field-" + templateError(te.err), true
	}
	return "", false
}

// lowerInvariant keeps the dotted capital I, as invariant casing does.
func lowerInvariant(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\u0130' {
			return r
		}
		return unicode.ToLower(r)
	}, s)
}

// urlEncode is WebUtility.UrlEncode: ASCII letters, digits and -_.!*() stay,
// a space becomes + and every other byte becomes %XX in upper case.
func urlEncode(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		switch c := s[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', strings.IndexByte("-_.!*()", c) >= 0:
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.Write([]byte{'%', hexDigits[c>>4], hexDigits[c&15]})
		}
	}
	return b.String()
}

// urlDecode is WebUtility.UrlDecode: + becomes a space, and a % without two
// hex digits stays. Bytes that are not UTF-8 are not supported.
func urlDecode(s string) (string, error) {
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '+':
			b = append(b, ' ')
		case '%':
			if i+2 < len(s) {
				if decoded, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
					b = append(b, decoded[0])
					i += 2
					continue
				}
			}
			b = append(b, c)
		default:
			b = append(b, c)
		}
	}
	if !utf8.Valid(b) {
		return "", errEncodingUnsupported
	}
	return string(b), nil
}

// htmlEntityNames are the HTML 4 named character references and apos, the
// set WebUtility.HtmlDecode knows.
var htmlEntityNames = func() map[string]bool {
	const names = "quot amp apos lt gt " +
		"nbsp iexcl cent pound curren yen brvbar sect uml copy ordf laquo not shy reg macr " +
		"deg plusmn sup2 sup3 acute micro para middot cedil sup1 ordm raquo frac14 frac12 frac34 iquest " +
		"Agrave Aacute Acirc Atilde Auml Aring AElig Ccedil Egrave Eacute Ecirc Euml Igrave Iacute Icirc Iuml " +
		"ETH Ntilde Ograve Oacute Ocirc Otilde Ouml times Oslash Ugrave Uacute Ucirc Uuml Yacute THORN szlig " +
		"agrave aacute acirc atilde auml aring aelig ccedil egrave eacute ecirc euml igrave iacute icirc iuml " +
		"eth ntilde ograve oacute ocirc otilde ouml divide oslash ugrave uacute ucirc uuml yacute thorn yuml " +
		"OElig oelig Scaron scaron Yuml fnof circ tilde " +
		"Alpha Beta Gamma Delta Epsilon Zeta Eta Theta Iota Kappa Lambda Mu Nu Xi Omicron Pi Rho Sigma Tau Upsilon Phi Chi Psi Omega " +
		"alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigmaf sigma tau upsilon phi chi psi omega " +
		"thetasym upsih piv ensp emsp thinsp zwnj zwj lrm rlm ndash mdash lsquo rsquo sbquo ldquo rdquo bdquo " +
		"dagger Dagger bull hellip permil prime Prime lsaquo rsaquo oline frasl euro image weierp real trade alefsym " +
		"larr uarr rarr darr harr crarr lArr uArr rArr dArr hArr forall part exist empty nabla isin notin ni prod sum " +
		"minus lowast radic prop infin ang and or cap cup int there4 sim cong asymp ne equiv le ge sub sup nsub sube supe " +
		"oplus otimes perp sdot lceil rceil lfloor rfloor lang rang loz spades clubs hearts diams"
	set := map[string]bool{}
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}()

var htmlReference = regexp.MustCompile(`&(#[0-9]+|#[xX][0-9a-fA-F]+|[A-Za-z][A-Za-z0-9]*);`)

// htmlDecode decodes only references that end in ';'. Unknown names and
// numbers that are not Unicode scalar values stay as written.
func htmlDecode(s string) string {
	return htmlReference.ReplaceAllStringFunc(s, func(ref string) string {
		body := ref[1 : len(ref)-1]
		if number, ok := strings.CutPrefix(body, "#"); ok {
			base := 10
			if number[0] == 'x' || number[0] == 'X' {
				number, base = number[1:], 16
			}
			n, err := strconv.ParseUint(number, base, 32)
			if err != nil || n > utf8.MaxRune || !utf8.ValidRune(rune(n)) {
				return ref
			}
			return string(rune(n))
		}
		switch {
		case !htmlEntityNames[body]:
			return ref
		case body == "lang":
			// HTML 4 angle brackets; HTML 5 moved these names.
			return "\u2329"
		case body == "rang":
			return "\u232a"
		}
		return html.UnescapeString(ref)
	})
}

// removeDiacritics drops the non-spacing marks of the canonical
// decomposition. .NET tests UTF-16 units, so marks outside the BMP stay.
func removeDiacritics(s string) string {
	return norm.NFC.String(strings.Map(func(r rune) rune {
		if r <= 0xFFFF && unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(s)))
}

// validateWords keeps the words of list that also occur in value, splitting
// both on the genre delimiters.
func validateWords(list, value string) string {
	words := func(s string) []string {
		var out []string
		for _, part := range strings.FieldsFunc(lowerInvariant(s), func(r rune) bool { return strings.ContainsRune(genreDelimiters, r) }) {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		return out
	}
	present := map[string]bool{}
	for _, word := range words(value) {
		present[word] = true
	}
	var kept []string
	for _, word := range words(list) {
		if present[word] {
			kept = append(kept, word)
			delete(present, word) // Intersect yields each word once.
		}
	}
	return strings.Join(kept, ", ")
}
