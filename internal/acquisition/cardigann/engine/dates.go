package engine

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// This file implements bounded subsets of Prowlarr's DateTimeUtil and
// ParseUtil.GetBytes at v3.1.0.5799 for the size and date fields and the
// timeago, reltime and fuzzytime filters. Prowlarr reads the host's local
// time zone; the extractor treats it as UTC, and relative dates read the
// case's deterministic clock.

var (
	// errDateInvalid and errSizeInvalid mark values that Prowlarr rejects
	// with an exception, which fails the field.
	errDateInvalid = errors.New("invalid date")
	errSizeInvalid = errors.New("invalid size")
	// errDateUnsupported and errSizeUnsupported mark values outside the
	// subset, which fail the fixture.
	errDateUnsupported = errors.New("unsupported date")
	errSizeUnsupported = errors.New("unsupported size")
	// errDateClock marks a relative date in a case without a clock.
	errDateClock = errors.New("date clock")
)

// clock is a case's deterministic current time.
type clock struct {
	now time.Time
	set bool
}

func newClock(now *time.Time) clock {
	if now == nil {
		return clock{}
	}
	// .NET DateTime has 100 ns ticks.
	return clock{now: now.UTC().Truncate(100 * time.Nanosecond), set: true}
}

func (c clock) get() (time.Time, error) {
	if !c.set {
		return time.Time{}, errDateClock
	}
	return c.now, nil
}

var (
	rfc1123Z         = mustNetFormat("ddd, dd MMM yyyy HH':'mm':'ss z")
	standalone12Hour = []*netFormat{mustNetFormat("h:mmtt"), mustNetFormat("h:mm tt")}
)

func mustNetFormat(format string) *netFormat {
	f, ok := compileNetFormat(format)
	if !ok {
		panic("invalid .NET format " + format)
	}
	return f
}

// formatRFC1123Z formats t with Prowlarr's Rfc1123ZPattern in a UTC local
// zone, where the z offset is +0.
func formatRFC1123Z(t time.Time) string {
	return t.UTC().Format("Mon, 02 Jan 2006 15:04:05") + " +0"
}

// dotnetTrim trims white space as .NET's String.Trim does.
func dotnetTrim(s string) string { return strings.TrimFunc(s, unicode.IsSpace) }

var (
	timeAgoWord   = regexp.MustCompile(`(?i)\bago`)
	todayWord     = regexp.MustCompile(`(?i)\btoday(?:[\s,]+(?:at){0,1}\s*|[\s,]*|$)`)
	tomorrowWord  = regexp.MustCompile(`(?i)\btomorrow(?:[\s,]+(?:at){0,1}\s*|[\s,]*|$)`)
	yesterdayWord = regexp.MustCompile(`(?i)\byesterday(?:[\s,]+(?:at){0,1}\s*|[\s,]*|$)`)
	dayOfWeekAt   = regexp.MustCompile(`(?i)\b(monday|tuesday|wednesday|thursday|friday|saturday|sunday)\s+at\s+`)
	missingYear   = regexp.MustCompile(`^(\d{1,2}-\d{1,2})(\s|$)`)
	missingYear2  = regexp.MustCompile(`^(\d{1,2}\s+\w{3})\s+(\d{1,2}\:\d{1,2}.*)$`)
	timeAgoPart   = regexp.MustCompile(`\s*?([\d\.]+)\s*?([^\d\s\.]+)\s*?`)
	clockTime     = regexp.MustCompile(`^(\d{1,2}):(\d{2})(?::(\d{2}))?$`)
	// numericISODate is DateTimeRoutines' [yy]yy-mm-dd matcher restricted to
	// a four-digit year at the start of the value, with single hyphens.
	numericISODate = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})`)
	// isoTimeStart is the "<date> [h]h:mm" head of TryParseTime's second
	// pattern. Its .NET lookbehind (?<=^\s*,?\s+|^\s*at\s*|^\s*[T\-]\s*) is
	// anchored at the end of the date, so it is a prefix here.
	isoTimeStart = regexp.MustCompile(`^(?:` + dotnetSpace + `*,?` + dotnetSpace + `+|` + dotnetSpace + `*at` + dotnetSpace +
		`*|` + dotnetSpace + `*[T\-]` + dotnetSpace + `*)(\d{1,2})` + dotnetSpace + `*:` + dotnetSpace + `*(\d{2})`)
	isoTimeSeconds = regexp.MustCompile(`^` + dotnetSpace + `*:` + dotnetSpace + `*(\d{2})`)
	isoTimeAMPM    = regexp.MustCompile(`^` + dotnetSpace + `*(AM|am|PM|pm)`)
	isoTimeZone    = regexp.MustCompile(`^` + dotnetSpace + `*(?:UTC|GMT|CST|EST)`)
	// slashDates are TryParseDate's dd/mm/yy forms, one per separator because
	// RE2 has no backreference. They are tried before [yy]yy-mm-dd.
	slashDates = []*regexp.Regexp{
		regexp.MustCompile(`(?:^|\D)\d{1,2}\s*/+\s*\d{1,2}\s*/+\s*(?:\d{2}|\d{4})(?:$|\D)`),
		regexp.MustCompile(`(?:^|\D)\d{1,2}\s*\\+\s*\d{1,2}\s*\\+\s*(?:\d{2}|\d{4})(?:$|\D)`),
		regexp.MustCompile(`(?:^|\D)\d{1,2}\s*\.+\s*\d{1,2}\s*\.+\s*(?:\d{2}|\d{4})(?:$|\D)`),
	}
)

// dotnetSpace is .NET's \s for ASCII input.
const dotnetSpace = `[\t\n\v\f\r ]`

const maxTimeAgoParts = 64

// fromUnknown follows DateTimeUtil.FromUnknown for the date field and the
// fuzzytime filter. The input must be ASCII after trimming, so the .NET and
// Go regular expressions agree. Of DateTimeRoutines' fuzzy fallback only
// numeric yyyy-M-d dates and standalone 12-hour times are supported.
// A standalone time uses today in the case clock.
func fromUnknown(s string, now clock) (time.Time, error) {
	s = dotnetTrim(s)
	if !isASCII(s) {
		return time.Time{}, errDateUnsupported
	}
	if t, ok, err := rfc1123Z.parse(s, now); err != nil || ok {
		return t, err
	}
	if s != "" && strings.Trim(s, "0123456789") == "" {
		if seconds, err := strconv.ParseInt(s, 10, 64); err == nil {
			// UnixTimestampToDateTime adds whole seconds to the epoch.
			if seconds > 253402300799 {
				return time.Time{}, errDateInvalid
			}
			return time.Unix(seconds, 0).UTC(), nil
		}
	}
	if strings.Contains(strings.ToLower(s), "now") {
		return now.get()
	}
	if timeAgoWord.MatchString(s) {
		t, err := fromTimeAgo(s, now)
		if errors.Is(err, errDateUnsupported) || errors.Is(err, errDateClock) {
			return t, err
		}
		if err != nil {
			return time.Time{}, errDateInvalid
		}
		return t, nil
	}
	for _, rel := range []struct {
		word *regexp.Regexp
		days int
	}{{todayWord, 0}, {yesterdayWord, -1}, {tomorrowWord, 1}} {
		if m := rel.word.FindString(s); m != "" {
			return relativeDay(strings.ReplaceAll(s, m, ""), rel.days, -1, now)
		}
	}
	if m := dayOfWeekAt.FindStringSubmatch(s); m != nil {
		weekday := 0
		for i, name := range invariantDays {
			if strings.EqualFold(m[1], name) {
				weekday = i
			}
		}
		return relativeDay(strings.ReplaceAll(s, m[0], ""), 0, weekday, now)
	}
	if m := missingYear.FindStringSubmatch(s); m != nil {
		current, err := now.get()
		if err != nil {
			return time.Time{}, err
		}
		s = strings.ReplaceAll(s, m[1], strconv.Itoa(current.Year())+"-"+m[1])
	}
	if missingYear2.MatchString(s) {
		return time.Time{}, errDateUnsupported
	}
	for _, layout := range standalone12Hour {
		if t, ok, err := layout.parse(s, now); err != nil || ok {
			return t, err
		}
	}
	return fuzzyNumericDate(s)
}

// relativeDay returns the current UTC date plus a time of day, moved by days
// or back to the given weekday (-1 for none).
func relativeDay(rest string, days, weekday int, now clock) (time.Time, error) {
	offset, err := parseTimeOfDay(rest)
	if err != nil {
		return time.Time{}, err
	}
	current, err := now.get()
	if err != nil {
		return time.Time{}, err
	}
	t := time.Date(current.Year(), current.Month(), current.Day(), 0, 0, 0, 0, time.UTC).Add(offset).AddDate(0, 0, days)
	if weekday >= 0 {
		for int(t.Weekday()) != weekday {
			t = t.AddDate(0, 0, -1)
		}
	}
	return t, nil
}

// parseTimeOfDay follows ParseTimeSpan for blank text and H:mm[:ss]; other
// text would go through DateTime.Parse and is unsupported.
func parseTimeOfDay(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	m := clockTime.FindStringSubmatch(s)
	if m == nil {
		return 0, errDateUnsupported
	}
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	sec := 0
	if m[3] != "" {
		sec, _ = strconv.Atoi(m[3])
	}
	if h > 23 || mi > 59 || sec > 59 {
		return 0, errDateUnsupported
	}
	return time.Duration(h)*time.Hour + time.Duration(mi)*time.Minute + time.Duration(sec)*time.Second, nil
}

// fuzzyNumericDate covers DateTimeRoutines.TryParseDateOrTime (US
// format) for a value that starts with a yyyy-mm-dd date. The time follows
// TryParseTime's "<date> [h]h:mm[:ss] [AM|PM] [UTC|GMT|CST|EST]" pattern,
// including its backtracking: the time must be followed by the end or a
// non-word character, so "10:00:05Z" matches "10:00" and drops the seconds.
// FromFuzzyTime returns the civil time and ignores any zone, as here. Text
// after the date that is not such a time, or a time out of range, leaves the
// date at midnight, as in DateTimeRoutines. A value that a dd/mm/yy form
// could match, or an invalid date, takes other paths in DateTimeRoutines and
// is unsupported. A value without any digit is rejected, as both matchers fail.
func fuzzyNumericDate(s string) (time.Time, error) {
	m := numericISODate.FindStringSubmatch(s)
	if m == nil || slices.ContainsFunc(slashDates, func(r *regexp.Regexp) bool { return r.MatchString(s) }) {
		if strings.IndexFunc(s, func(r rune) bool { return r >= '0' && r <= '9' }) < 0 {
			return time.Time{}, errDateInvalid
		}
		return time.Time{}, errDateUnsupported
	}
	rest := s[len(m[0]):]
	if rest != "" && rest[0] >= '0' && rest[0] <= '9' {
		// The .NET date pattern needs a non-digit after the day.
		return time.Time{}, errDateUnsupported
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	t, ok := civilTime(year, month, day)
	if !ok || year < 1000 {
		return time.Time{}, errDateUnsupported
	}
	tm := isoTimeStart.FindStringSubmatch(rest)
	if tm == nil {
		return t, nil
	}
	hour, _ := strconv.Atoi(tm[1])
	minute, _ := strconv.Atoi(tm[2])
	second, ampm, found := isoTimeTail(rest[len(tm[0]):])
	if !found || hour > 23 || minute > 59 || second > 59 {
		// TryParseTime fails, and TryParseDateOrTime keeps the date alone.
		return t, nil
	}
	switch {
	case (ampm == "PM" || ampm == "pm") && hour < 12:
		hour += 12
	case (ampm == "AM" || ampm == "am") && hour == 12:
		hour = 0
	}
	return t.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute + time.Duration(second)*time.Second), nil
}

// isoTimeTail matches the optional seconds, AM/PM and zone after the minutes
// in .NET's backtracking order and returns the first combination followed by
// the end or a non-word character. Trailing white space before such a
// character never changes the outcome, because the white space itself
// satisfies the lookahead.
func isoTimeTail(rest string) (second int, ampm string, ok bool) {
	for _, withSeconds := range []bool{true, false} {
		pos, sec := 0, 0
		if withSeconds {
			sm := isoTimeSeconds.FindStringSubmatch(rest)
			if sm == nil {
				continue
			}
			pos = len(sm[0])
			sec, _ = strconv.Atoi(sm[1])
		}
		for _, withAMPM := range []bool{true, false} {
			p, marker := pos, ""
			if withAMPM {
				am := isoTimeAMPM.FindStringSubmatch(rest[p:])
				if am == nil {
					continue
				}
				p += len(am[0])
				marker = am[1]
			}
			for _, withZone := range []bool{true, false} {
				q := p
				if withZone {
					z := isoTimeZone.FindString(rest[q:])
					if z == "" {
						continue
					}
					q += len(z)
				}
				if q == len(rest) || !isWordByte(rest[q]) {
					return sec, marker, true
				}
			}
		}
	}
	return 0, "", false
}

// isWordByte is .NET's \w for an ASCII byte.
func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// Ticks per unit, as .NET TimeSpan constants.
const (
	ticksPerSecond = 1e7
	ticksPerMinute = 60 * ticksPerSecond
	ticksPerHour   = 60 * ticksPerMinute
	ticksPerDay    = 24 * ticksPerHour
	minUnixSeconds = -62135596800 // 0001-01-01T00:00:00Z
)

// fromTimeAgo follows DateTimeUtil.FromTimeAgo, used by the timeago and
// reltime filters. Numbers are parsed as .NET float (single precision), and
// each TimeSpan.From* call truncates its double tick count, as .NET Core
// does. A failure returns errDateInvalid.
func fromTimeAgo(s string, now clock) (time.Time, error) {
	if !isASCII(s) {
		return time.Time{}, errDateUnsupported
	}
	s = strings.ToLower(s)
	if strings.Contains(s, "now") {
		return now.get()
	}
	s = strings.ReplaceAll(s, ",", "")
	s = strings.ReplaceAll(s, "ago", "")
	s = strings.ReplaceAll(s, "and", "")
	parts := timeAgoPart.FindAllStringSubmatch(s, maxTimeAgoParts+1)
	if len(parts) > maxTimeAgoParts {
		return time.Time{}, errDateUnsupported
	}
	var total int64
	for _, part := range parts {
		val, ok := coerceFloat32(part[1])
		if !ok {
			return time.Time{}, errDateInvalid
		}
		unit := part[2]
		var ticks float64
		switch {
		case strings.Contains(unit, "sec") || unit == "s":
			ticks = float64(val) * ticksPerSecond
		case strings.Contains(unit, "min") || unit == "m":
			ticks = float64(val) * ticksPerMinute
		case strings.Contains(unit, "hour") || strings.Contains(unit, "hr") || unit == "h":
			ticks = float64(val) * ticksPerHour
		case strings.Contains(unit, "day") || unit == "d":
			ticks = float64(val) * ticksPerDay
		case strings.Contains(unit, "week") || strings.Contains(unit, "wk") || unit == "w":
			ticks = float64(val*7) * ticksPerDay
		case strings.Contains(unit, "month") || unit == "mo":
			ticks = float64(val*30) * ticksPerDay
		case strings.Contains(unit, "year") || unit == "y":
			ticks = float64(val*365) * ticksPerDay
		default:
			return time.Time{}, errDateInvalid
		}
		if math.IsInf(ticks, 0) || ticks >= math.MaxInt64 {
			return time.Time{}, errDateInvalid
		}
		next := int64(ticks)
		if total > math.MaxInt64-next {
			return time.Time{}, errDateInvalid
		}
		total += next
	}
	current, err := now.get()
	if err != nil {
		return time.Time{}, err
	}
	seconds := current.Unix() - total/ticksPerSecond
	nanos := int64(current.Nanosecond()) - total%ticksPerSecond*100
	if nanos < 0 {
		seconds--
		nanos += 1e9
	}
	if seconds < minUnixSeconds {
		return time.Time{}, errDateInvalid
	}
	return time.Unix(seconds, nanos).UTC(), nil
}

// normalizeNumber follows ParseUtil.NormalizeNumber for a floating-point
// value: keep digits, dots and commas, read commas as dots, and keep only the
// last dot. ok is false when the input has a non-ASCII digit, which .NET's
// parser would reject in a way the subset does not model.
func normalizeNumber(s string) (string, bool) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9', r == '.':
			b.WriteRune(r)
		case r == ',':
			b.WriteByte('.')
		case unicode.IsDigit(r):
			return "", false
		}
	}
	v := b.String()
	if v == "" {
		return "0", true
	}
	if last := strings.LastIndexByte(v, '.'); strings.Count(v, ".") > 1 {
		v = strings.ReplaceAll(v[:last], ".", "") + v[last:]
	}
	return v, true
}

func coerceFloat32(s string) (float32, bool) {
	v, ok := normalizeNumber(s)
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 32)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return float32(f), true
}

// parseBytes follows ParseUtil.GetBytes for the size field: the letters of
// the value select a binary unit and its digits, dots and commas form the
// number. Non-ASCII values and results beyond the int64 range are
// unsupported.
func parseBytes(s string) (int64, error) {
	if !isASCII(s) {
		return 0, errSizeUnsupported
	}
	var letters strings.Builder
	for i := range len(s) {
		if c := s[i]; 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' {
			letters.WriteByte(c)
		}
	}
	number, _ := normalizeNumber(s)
	value, err := strconv.ParseFloat(number, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return 0, errSizeUnsupported
		}
		return 0, errSizeInvalid
	}
	unit := strings.ToLower(strings.ReplaceAll(letters.String(), "i", ""))
	steps := 0
	switch {
	case strings.Contains(unit, "kb"):
		steps = 1
	case strings.Contains(unit, "mb"):
		steps = 2
	case strings.Contains(unit, "gb"):
		steps = 3
	case strings.Contains(unit, "tb"):
		steps = 4
	}
	for range steps {
		value *= 1024
	}
	if value >= math.MaxInt64 {
		return 0, errSizeUnsupported
	}
	return int64(value), nil
}
