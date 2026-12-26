package engine

import (
	"strings"
	"time"
)

// This file implements the subset of .NET's DateTime.ParseExact that the
// offline extractor needs for Cardigann dateparse layouts and Prowlarr's
// RFC 1123 pattern, with the invariant culture and DateTimeStyles.None.
//
// Supported custom specifiers: y (1-2 digit two-digit year), yy, yyyy; M, MM,
// MMM, MMMM; d, dd, ddd, dddd; H, HH, h, hh, m, mm, s, ss; f to fffffff; tt;
// z, zz, zzz. Quoted literals, backslash escapes, % before a single specifier,
// and the invariant ':' and '/' separators are supported. Other specifiers (F,
// t, g, K), a repeated field, a format of one character (a standard format)
// and the literal word GMT, which .NET treats specially, are outside the
// subset and fail to compile.

type netToken struct {
	spec byte // zero for a literal
	n    int
	lit  rune
}

type netFormat struct {
	tokens []netToken
}

var (
	invariantMonths = []string{"January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"}
	invariantDays   = []string{"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"}
)

// maxSpecifierCount is the largest repeat count of each supported specifier.
var maxSpecifierCount = map[byte]int{'y': 4, 'M': 4, 'd': 4, 'H': 2, 'h': 2, 'm': 2, 's': 2, 'f': 7, 't': 2, 'z': 3}

func compileNetFormat(format string) (*netFormat, bool) {
	runes := []rune(format)
	if len(runes) < 2 || strings.Contains(strings.ToUpper(format), "GMT") {
		return nil, false
	}
	f := &netFormat{}
	fields := map[string]bool{}
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case r == '\'' || r == '"':
			closed := false
			for i++; i < len(runes); i++ {
				if runes[i] == r {
					closed = true
					break
				}
				if runes[i] == '\\' {
					if i++; i == len(runes) {
						return nil, false
					}
				}
				f.tokens = append(f.tokens, netToken{lit: runes[i]})
			}
			if !closed {
				return nil, false
			}
		case r == '\\':
			if i++; i == len(runes) {
				return nil, false
			}
			f.tokens = append(f.tokens, netToken{lit: runes[i]})
		case r == '%':
			if i+1 == len(runes) || maxSpecifierCount[byte(runes[i+1])] == 0 || runes[i+1] > 0x7f ||
				i+2 < len(runes) && runes[i+2] == runes[i+1] {
				return nil, false
			}
		case r < 0x80 && maxSpecifierCount[byte(r)] > 0:
			n := 1
			for i+1 < len(runes) && runes[i+1] == r {
				i++
				n++
			}
			spec := byte(r)
			if n > maxSpecifierCount[spec] || spec == 'y' && n == 3 || spec == 't' && n == 1 {
				return nil, false
			}
			name := string(spec)
			switch {
			case spec == 'M' && n >= 3:
				name = "M"
			case spec == 'd' && n >= 3:
				name = "weekday"
			case spec == 'H':
				name = "h"
			}
			if fields[name] {
				return nil, false
			}
			fields[name] = true
			f.tokens = append(f.tokens, netToken{spec: spec, n: n})
		case r < 0x80 && strings.ContainsRune("FgK", r):
			return nil, false
		default:
			f.tokens = append(f.tokens, netToken{lit: r})
		}
	}
	return f, true
}

// netParse holds the fields of one exact parse; -1 marks a missing field.
type netParse struct {
	year, month, day, weekday, hour, minute, second int
	fraction                                        time.Duration
	ampm                                            int // 0 none, 1 AM, 2 PM
	offset                                          *time.Duration
}

// parse returns the parsed time in UTC, treating local time as UTC. ok is
// false when .NET would reject the input; err is errDateUnsupported or
// errDateClock for inputs outside the subset or without a clock.
func (f *netFormat) parse(input string, now clock) (time.Time, bool, error) {
	if !isASCII(input) {
		return time.Time{}, false, errDateUnsupported
	}
	p := netParse{year: -1, month: -1, day: -1, weekday: -1, hour: -1, minute: -1, second: -1}
	s := input
	for _, t := range f.tokens {
		if t.spec == 0 {
			if s == "" || []rune(s)[0] != t.lit {
				return time.Time{}, false, nil
			}
			s = s[len(string(t.lit)):]
			continue
		}
		var ok bool
		switch t.spec {
		case 'y':
			var year int
			if year, s, ok = netDigits(s, t.n); ok && t.n <= 2 {
				// The invariant calendar's TwoDigitYearMax is 2049.
				if year <= 49 {
					year += 2000
				} else {
					year += 1900
				}
			}
			p.year = year
		case 'M':
			if t.n <= 2 {
				p.month, s, ok = netDigits(s, t.n)
			} else {
				p.month, s, ok = netName(s, invariantMonths, t.n == 3)
				p.month++
			}
		case 'd':
			if t.n <= 2 {
				p.day, s, ok = netDigits(s, t.n)
			} else {
				p.weekday, s, ok = netName(s, invariantDays, t.n == 3)
			}
		case 'H', 'h':
			p.hour, s, ok = netDigits(s, t.n)
		case 'm':
			p.minute, s, ok = netDigits(s, t.n)
		case 's':
			p.second, s, ok = netDigits(s, t.n)
		case 'f':
			var digits int
			if digits, s, ok = netExactDigits(s, t.n); ok {
				p.fraction = time.Duration(digits)
				for range 9 - t.n {
					p.fraction *= 10
				}
			}
		case 't':
			switch {
			case strings.HasPrefix(s, "AM"):
				p.ampm, s, ok = 1, s[2:], true
			case strings.HasPrefix(s, "PM"):
				p.ampm, s, ok = 2, s[2:], true
			case len(s) >= 2 && (strings.EqualFold(s[:2], "AM") || strings.EqualFold(s[:2], "PM")):
				// .NET compares the designator ignoring case; keep the
				// subset to the invariant spelling.
				return time.Time{}, false, errDateUnsupported
			}
		case 'z':
			var offset time.Duration
			if offset, s, ok = netOffset(s, t.n); ok {
				p.offset = &offset
			}
		}
		if !ok {
			return time.Time{}, false, nil
		}
	}
	if s != "" {
		return time.Time{}, false, nil
	}
	return p.resolve(now)
}

func (p netParse) resolve(now clock) (time.Time, bool, error) {
	if p.ampm != 0 {
		switch {
		case p.hour < 0:
			p.hour = 0
		case p.ampm == 1 && p.hour > 12, p.hour > 23:
			return time.Time{}, false, nil
		}
		if p.ampm == 1 && p.hour == 12 {
			p.hour = 0
		} else if p.ampm == 2 && p.hour < 12 {
			p.hour += 12
		}
	}
	if p.year < 0 || p.month < 0 || p.day < 0 {
		// CheckDefaultDateTime fills missing date parts from the current
		// date, which depends on the parsed offset; keep that outside the
		// subset.
		needNow := p.year < 0
		if p.offset != nil && needNow {
			return time.Time{}, false, errDateUnsupported
		}
		var current time.Time
		if needNow {
			var err error
			if current, err = now.get(); err != nil {
				return time.Time{}, false, err
			}
		}
		switch {
		case p.month < 0 && p.day < 0 && p.year < 0:
			p.year, p.month, p.day = current.Year(), int(current.Month()), current.Day()
		case p.month < 0 && p.day < 0:
			p.month, p.day = 1, 1
		default:
			if p.year < 0 {
				p.year = current.Year()
			}
			if p.month < 0 {
				p.month = 1
			}
			if p.day < 0 {
				p.day = 1
			}
		}
	}
	p.hour, p.minute, p.second = max(p.hour, 0), max(p.minute, 0), max(p.second, 0)
	if p.hour > 23 || p.minute > 59 || p.second > 59 {
		return time.Time{}, false, nil
	}
	t, ok := civilTime(p.year, p.month, p.day)
	if !ok || p.weekday >= 0 && int(t.Weekday()) != p.weekday {
		return time.Time{}, false, nil
	}
	t = t.Add(time.Duration(p.hour)*time.Hour + time.Duration(p.minute)*time.Minute + time.Duration(p.second)*time.Second + p.fraction)
	if p.offset != nil {
		t = t.Add(-*p.offset)
		if t.Year() < 1 || t.Year() > 9999 {
			return time.Time{}, false, nil
		}
	}
	return t, true, nil
}

// civilTime returns midnight UTC of a valid Gregorian date in years 1-9999.
func civilTime(year, month, day int) (time.Time, bool) {
	if year < 1 || year > 9999 || month < 1 || month > 12 || day < 1 {
		return time.Time{}, false
	}
	t := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	return t, t.Day() == day
}

// netDigits parses one or two ASCII digits for a count of one, otherwise
// exactly n digits, as .NET's ParseDigits does.
func netDigits(s string, n int) (int, string, bool) {
	if n == 1 {
		v, rest, ok := netExactDigits(s, 1)
		if ok && rest != "" && isASCIIDigit(rest[0]) {
			return v*10 + int(rest[0]-'0'), rest[1:], true
		}
		return v, rest, ok
	}
	return netExactDigits(s, n)
}

func netExactDigits(s string, n int) (int, string, bool) {
	if len(s) < n {
		return 0, s, false
	}
	v := 0
	for i := range n {
		if !isASCIIDigit(s[i]) {
			return 0, s, false
		}
		v = v*10 + int(s[i]-'0')
	}
	return v, s[n:], true
}

// netName matches an invariant month or day name, or its three-letter
// abbreviation, ignoring ASCII case, and returns its zero-based index.
func netName(s string, names []string, abbreviated bool) (int, string, bool) {
	best, length := -1, 0
	for i, name := range names {
		if abbreviated {
			name = name[:3]
		}
		if len(name) > length && len(s) >= len(name) && strings.EqualFold(s[:len(name)], name) {
			best, length = i, len(name)
		}
	}
	if best < 0 {
		return 0, s, false
	}
	return best, s[length:], true
}

// netOffset parses a signed z, zz or zzz offset. Offsets beyond 14 hours are
// outside the subset and rejected here.
func netOffset(s string, n int) (time.Duration, string, bool) {
	if s == "" || s[0] != '+' && s[0] != '-' {
		return 0, s, false
	}
	negative := s[0] == '-'
	s = s[1:]
	var hours, minutes int
	var ok bool
	switch n {
	case 1:
		hours, s, ok = netDigits(s, 1)
	case 2:
		hours, s, ok = netExactDigits(s, 2)
	default:
		if hours, s, ok = netExactDigits(s, 2); ok {
			s = strings.TrimPrefix(s, ":")
			minutes, s, ok = netExactDigits(s, 2)
		}
	}
	if !ok || minutes > 59 || hours > 14 || hours == 14 && minutes > 0 {
		return 0, s, false
	}
	offset := time.Duration(hours)*time.Hour + time.Duration(minutes)*time.Minute
	if negative {
		offset = -offset
	}
	return offset, s, true
}

func isASCIIDigit(b byte) bool { return '0' <= b && b <= '9' }

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// goLayoutReplacer applies Prowlarr's ParseDateTimeGoLang conversion from a Go
// layout to a .NET format: ordered, ordinal, replace-all steps.
var goLayoutSteps = [][2]string{
	{"2006", "yyyy"}, {"06", "yy"},
	{"January", "MMMM"}, {"Jan", "MMM"}, {"01", "MM"},
	{"Monday", "dddd"}, {"Mon", "ddd"}, {"02", "dd"}, {"2", "d"},
	{"05", "ss"}, {"15", "HH"}, {"03", "hh"}, {"3", "h"}, {"04", "mm"}, {"4", "m"}, {"5", "s"},
	{"1", "M"},
	{".0000", "ffff"}, {".000", "fff"}, {".00", "ff"}, {".0", "f"},
	{".9999", "FFFF"}, {".999", "FFF"}, {".99", "FF"}, {".9", "F"},
	{"PM", "tt"}, {"pm", "tt"},
	{"Z07:00", "'Z'zzz"}, {"Z07", "'Z'zz"}, {"Z07:00", "'Z'zzz"}, {"Z07", "'Z'zz"},
	{"-07:00", "zzz"}, {"-07", "zz"},
}

func convertGoLayout(layout string) string {
	for _, step := range goLayoutSteps {
		layout = strings.ReplaceAll(layout, step[0], step[1])
	}
	return layout
}

// dateLayout is a compiled dateparse or timeparse argument. direct is the
// layout used as a .NET format, tried first when the layout contains y, h or
// d in any case; converted is the layout after the Go conversion.
type dateLayout struct {
	direct, converted *netFormat
}

func compileDateLayout(layout string) (*dateLayout, bool) {
	d := &dateLayout{}
	if strings.ContainsAny(layout, "yYhHdD") {
		var ok bool
		if d.direct, ok = compileNetFormat(layout); !ok {
			return nil, false
		}
	}
	var ok bool
	if d.converted, ok = compileNetFormat(convertGoLayout(layout)); !ok {
		return nil, false
	}
	return d, true
}

// apply follows Prowlarr's dateparse filter: the trimmed value is parsed with
// the direct format, then with the converted one, and formatted with the
// RFC 1123 pattern. A value that does not parse is returned unchanged.
func (d *dateLayout) apply(value string, now clock) (string, error) {
	trimmed := dotnetTrim(value)
	for _, f := range []*netFormat{d.direct, d.converted} {
		if f == nil {
			continue
		}
		t, ok, err := f.parse(trimmed, now)
		if err != nil {
			return "", err
		}
		if ok {
			return formatRFC1123Z(t), nil
		}
	}
	return value, nil
}
