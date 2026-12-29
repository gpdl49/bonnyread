package engine

import (
	"errors"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Release field names follow CardigannParser.ParseFields in Prowlarr
// v3.1.0.5799. A field name outside its switch only binds .Result, as the
// switch's default case does, so it is an intermediate like an
// underscore-prefixed name. Names that ParseFields handles but the extractor
// does not are reported, never dropped.

// releaseFieldKinds lists the ParseFields names the extractor converts.
var releaseFieldKinds = map[string]string{
	"title": "text", "download": "text", "details": "text", "category": "text",
	"size": "size", "date": "date", "seeders": "count", "leechers": "count",
	"categorydesc": "text", "magnet": "text",
	"description": "text", "infohash": "text", "author": "text", "booktitle": "text",
	"publisher": "text", "artist": "text", "album": "text", "label": "text", "track": "text",
	"grabs": "int", "files": "int", "year": "int",
	"downloadvolumefactor": "double", "uploadvolumefactor": "double", "minimumratio": "double",
	"minimumseedtime": "long",

	"imdb": "id", "imdbid": "id", "tmdbid": "id", "rageid": "id", "tvdbid": "id",
	"tvmazeid": "id", "traktid": "id", "doubanid": "id",
	"poster": "poster", "genre": "genre",
}

// unconvertedReleaseFields are ParseFields names the extractor cannot yet
// convert.
var unconvertedReleaseFields = []string{"comments"}

// implicitOptionalFields is CardigannBase.OptionalFields: these field keys
// are optional without optional: true.
var implicitOptionalFields = []string{
	"imdb", "imdbid", "tmdbid", "rageid", "tvdbid", "tvmazeid", "traktid", "doubanid",
	"poster", "banner", "description", "genre",
}

// textAttributes are text fields copied to Release attributes under their
// Torznab names.
var textAttributes = []string{"description", "infohash", "author", "booktitle", "publisher", "artist", "album", "label", "track"}

// idAttributes maps ID fields to their Release attribute names.
var idAttributes = map[string]string{
	"imdb": "imdbid", "imdbid": "imdbid", "tmdbid": "tmdbid", "rageid": "rageid", "tvdbid": "tvdbid",
	"tvmazeid": "tvmazeid", "traktid": "traktid", "doubanid": "doubanid",
}

// fieldNameKind returns the fixed failure code for an unsupported field
// name, or empty text for a converted or intermediate field.
func fieldNameKind(name string) string {
	switch {
	case name == "":
		return "unsupported-fields"
	case strings.Contains(name, "|"):
		return "unsupported-field-modifier"
	case slices.Contains(unconvertedReleaseFields, name):
		return "unsupported-fields"
	}
	return ""
}

var (
	// errConversionThrows is a ParseUtil conversion that throws, such as
	// int.Parse failing with a FormatException or OverflowException.
	errConversionThrows = errors.New("conversion threw")
	// errNumberUnsupported marks double results that .NET formats with
	// culture-specific symbols, such as infinity.
	errNumberUnsupported = errors.New("unsupported number")
	// errPosterUnsupported marks poster URLs outside HTTP(S).
	errPosterUnsupported = errors.New("unsupported poster")
)

// coercionText follows ParseUtil.NormalizeNumber. char.IsDigit keeps
// non-ASCII decimal digits of the Basic Multilingual Plane, which the
// invariant-culture parse then rejects, so they throw here.
func coercionText(s string, isInt bool) (string, error) {
	b := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case '0' <= r && r <= '9', r == '.', r == ',':
			b = append(b, byte(r))
		case r <= 0xFFFF && unicode.IsDigit(r):
			return "", errConversionThrows
		}
	}
	v := string(b)
	if isInt {
		if strings.Contains(v, ",") && strings.Contains(v, ".") {
			return v, nil
		}
		if v == "" {
			return "0", nil
		}
		return strings.ReplaceAll(v, ".", ","), nil
	}
	if v == "" {
		v = "0"
	}
	v = strings.ReplaceAll(v, ",", ".")
	if last := strings.LastIndexByte(v, '.'); strings.Count(v, ".") > 1 {
		v = strings.ReplaceAll(v[:last], ".", "") + v[last:]
	}
	return v, nil
}

// parseDotNetInteger parses a normalized number with NumberStyles.Any and
// the invariant culture into a signed integer of the given bit size. ','
// is a group separator after the first digit and before the decimal point;
// one '.' is the decimal point. Nonzero fractional digits overflow.
func parseDotNetInteger(s string, bits int) (int64, error) {
	var integer []byte
	digits, decimal, fraction := false, false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case '0' <= c && c <= '9':
			digits = true
			if decimal {
				fraction = fraction || c != '0'
			} else if len(integer) > 0 || c != '0' {
				integer = append(integer, c)
			}
		case c == ',' && digits && !decimal:
		case c == '.' && !decimal:
			decimal = true
		default:
			return 0, errConversionThrows
		}
	}
	if !digits || fraction || len(integer) > 19 {
		return 0, errConversionThrows
	}
	if len(integer) == 0 {
		return 0, nil
	}
	n, err := strconv.ParseInt(string(integer), 10, bits)
	if err != nil {
		return 0, errConversionThrows
	}
	return n, nil
}

// coerceInteger is ParseUtil.CoerceInt (32 bits) or CoerceLong (64 bits).
func coerceInteger(s string, bits int) (int64, error) {
	v, err := coercionText(s, true)
	if err != nil {
		return 0, err
	}
	return parseDotNetInteger(v, bits)
}

// coerceDouble is ParseUtil.CoerceDouble. Results are finite and
// non-negative, because the normalized text holds only digits and one dot.
func coerceDouble(s string) (float64, error) {
	v, err := coercionText(s, false)
	if err != nil {
		return 0, err
	}
	f, err := strconv.ParseFloat(v, 64)
	if errors.Is(err, strconv.ErrRange) && math.IsInf(f, 0) {
		return 0, errNumberUnsupported
	}
	if err != nil {
		return 0, errConversionThrows
	}
	return f, nil
}

// formatDotNetDouble formats a finite non-negative double as .NET's
// Double.ToString() does with the invariant culture: the shortest
// round-trip digits, in scientific notation when the decimal scale is
// above max(17, digits) or below -3. Prowlarr v3.1.0.5799 targets .NET 10,
// whose Number.Formatting uses Math.Max(DigitsCount, MaxRoundTripDigits).
func formatDotNetDouble(f float64) string {
	if f == 0 {
		return "0"
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mantissa, exp, _ := strings.Cut(e, "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	exponent, _ := strconv.Atoi(exp)
	scale := exponent + 1
	if scale > max(17, len(digits)) || scale < -3 {
		var b strings.Builder
		b.WriteByte(digits[0])
		if len(digits) > 1 {
			b.WriteByte('.')
			b.WriteString(digits[1:])
		}
		b.WriteByte('E')
		if exponent < 0 {
			b.WriteByte('-')
			exponent = -exponent
		} else {
			b.WriteByte('+')
		}
		if exponent < 10 {
			b.WriteByte('0')
		}
		b.WriteString(strconv.Itoa(exponent))
		return b.String()
	}
	switch {
	case scale <= 0:
		return "0." + strings.Repeat("0", -scale) + digits
	case scale >= len(digits):
		return digits + strings.Repeat("0", scale-len(digits))
	}
	return digits[:scale] + "." + digits[scale:]
}

// formatAttributeDouble is the canonical attribute spelling of a double.
func formatAttributeDouble(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// longFromString is ParseUtil.GetLongFromString followed by the unchecked
// (int) cast of the ID fields: the first run of ASCII digits, or zero.
func longFromString(s string) (int32, error) {
	start := strings.IndexFunc(s, func(r rune) bool { return '0' <= r && r <= '9' })
	if start < 0 {
		return 0, nil
	}
	end := start
	for end < len(s) && '0' <= s[end] && s[end] <= '9' {
		end++
	}
	n, err := coerceInteger(s[start:end], 64)
	if err != nil {
		return 0, err
	}
	return int32(n), nil // #nosec G115 -- C# unchecked (int) cast wraps.
}

// genreDelimiters are the genre case's split characters.
var genreDelimiters = ", /)(.;[]\"|:"

// splitGenres follows the genre case: split on the delimiters, trim and
// drop empty entries, keep the first of each ordinal duplicate and then
// replace underscores with spaces.
func splitGenres(s string) []string {
	var genres []string
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(genreDelimiters, r) }) {
		part = strings.TrimFunc(part, unicode.IsSpace)
		if part != "" && !slices.Contains(genres, part) {
			genres = append(genres, part)
		}
	}
	for i, g := range genres {
		genres[i] = strings.ReplaceAll(g, "_", " ")
	}
	return genres
}

// resolvePoster resolves a non-blank poster against the response URL, as
// ResolvePath does.
func resolvePoster(base *url.URL, value string) (string, error) {
	u, err := base.Parse(value)
	if err != nil {
		return "", errConversionThrows
	}
	if !isHTTP(u) {
		return "", errPosterUnsupported
	}
	return u.String(), nil
}

// convertReleaseField converts a ParseFields field after its filters and
// default, stores its typed value and returns the text that .Result holds.
func (t *typedFields) convertReleaseField(name, value string) (string, error) {
	switch releaseFieldKinds[name] {
	case "count":
		// ParseFields reads seeders with CoerceInt and leechers with
		// CoerceLong, and zeroes values of 5,000,000 or more (Prowlarr #6558).
		bits := 64
		if name == "seeders" {
			bits = 32
		}
		n, err := coerceInteger(value, bits)
		if err != nil {
			return "", err
		}
		if n >= 5000000 {
			n = 0
		}
		return strconv.FormatInt(n, 10), nil
	case "int":
		n, err := coerceInteger(value, 32)
		if err != nil {
			return "", err
		}
		t.setAttribute(name, strconv.FormatInt(n, 10))
		return strconv.FormatInt(n, 10), nil
	case "long":
		n, err := coerceInteger(value, 64)
		if err != nil {
			return "", err
		}
		t.setAttribute(name, strconv.FormatInt(n, 10))
		return strconv.FormatInt(n, 10), nil
	case "double":
		f, err := coerceDouble(value)
		if err != nil {
			return "", err
		}
		t.setAttribute(name, formatAttributeDouble(f))
		return formatDotNetDouble(f), nil
	case "id":
		n, err := longFromString(value)
		if err != nil {
			return "", err
		}
		// Prowlarr's zero default means no ID.
		if n != 0 {
			t.setAttribute(idAttributes[name], strconv.FormatInt(int64(n), 10))
		} else {
			delete(t.attributes, idAttributes[name])
		}
		return strconv.FormatInt(int64(n), 10), nil
	case "poster":
		if strings.TrimSpace(value) == "" {
			return value, nil
		}
		poster, err := resolvePoster(t.base, value)
		if err != nil {
			return "", err
		}
		t.setAttribute("poster", poster)
		return poster, nil
	case "genre":
		genres := splitGenres(value)
		joined := strings.Join(genres, ", ")
		if len(genres) > 0 {
			t.setAttribute("genre", joined)
		}
		return joined, nil
	case "text":
		if slices.Contains(textAttributes, name) && strings.TrimSpace(value) != "" {
			t.setAttribute(name, value)
		}
	}
	return value, nil
}

func (t *typedFields) setAttribute(name, value string) {
	if t.attributes == nil {
		t.attributes = map[string]string{}
	}
	t.attributes[name] = value
}
