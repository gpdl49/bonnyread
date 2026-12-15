package naming

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

func text(get func(Movie) string) func(Movie, string) string {
	return func(m Movie, _ string) string { return get(m) }
}

func mediaInfo(get func(MediaInfo) string) func(Movie, string) string {
	return func(m Movie, _ string) string {
		if m.MediaInfo == nil {
			return ""
		}
		return get(*m.MediaInfo)
	}
}

// title is a movie title token. transform gets the title or, for an argument
// like ":DE|FR", the first of those translations the movie has.
func title(name string, transform func(string) string) TokenDef {
	return TokenDef{Name: name, Scope: ScopeContainer, Kind: KindText, Args: ArgTitle,
		Truncatable: true, Required: true, Identity: true,
		value: func(m Movie, arg string) string { return transform(translated(m, arg)) }}
}

func translated(m Movie, arg string) string {
	if arg != "" {
		for _, code := range strings.Split(strings.ToUpper(arg), "|") {
			if translation := m.TitleTranslations[code]; translation != "" {
				return translation
			}
		}
	}
	return m.Title
}

func optionalTitle(name string, identity bool, get func(Movie) string) TokenDef {
	return TokenDef{Name: name, Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate,
		Truncatable: true, Identity: identity, value: text(get)}
}

func fileText(name string, args ArgSpec, value func(Movie, string) string) TokenDef {
	return TokenDef{Name: name, Scope: ScopeFile, Kind: KindText, Args: args, value: value}
}

// movieTokens is the movie TokenSet: Radarr's tokens (docs/analysis/radarr.md
// §3.6) with the semantics of its FileNameBuilder, except translations.
var movieTokens = []TokenDef{
	title("Movie Title", func(title string) string { return title }),
	title("Movie TitleThe", titleThe),
	title("Movie CleanTitle", cleanTitle),
	title("Movie CleanTitleThe", cleanTitleThe),
	{Name: "Movie TitleFirstCharacter", Scope: ScopeContainer, Kind: KindText, Args: ArgLanguage,
		value: func(m Movie, arg string) string { return firstCharacter(titleThe(translated(m, arg))) }},
	optionalTitle("Movie OriginalTitle", true, func(m Movie) string { return m.OriginalTitle }),
	optionalTitle("Movie CleanOriginalTitle", true, func(m Movie) string { return cleanTitle(m.OriginalTitle) }),
	optionalTitle("Movie Collection", false, func(m Movie) string { return m.Collection }),
	optionalTitle("Movie CollectionThe", false, func(m Movie) string { return titleThe(m.Collection) }),
	optionalTitle("Movie CleanCollectionThe", false, func(m Movie) string { return cleanTitleThe(m.Collection) }),
	{Name: "Movie Certification", Scope: ScopeContainer, Kind: KindText, Args: ArgNone,
		value: text(func(m Movie) string { return m.Certification })},
	{Name: "Release Year", Scope: ScopeContainer, Kind: KindNumber, Args: ArgPad,
		value: text(func(m Movie) string { return positive(m.Year) })},
	{Name: "ImdbId", Scope: ScopeContainer, Kind: KindText, Args: ArgNone,
		value: text(func(m Movie) string { return m.IMDbID })},
	{Name: "TmdbId", Scope: ScopeContainer, Kind: KindNumber, Args: ArgPad,
		value: text(func(m Movie) string { return positive(m.TMDbID) })},

	fileText("Edition Tags", ArgTruncate, text(func(m Movie) string { return edition(m.EditionTags) })),
	fileText("Quality Full", ArgNone, text(func(m Movie) string {
		return joinNonEmpty(" ", m.QualityTitle, qualityProper(m), qualityReal(m))
	})),
	fileText("Quality Title", ArgNone, text(func(m Movie) string { return m.QualityTitle })),
	fileText("Quality Proper", ArgNone, text(qualityProper)),
	fileText("Quality Real", ArgNone, text(qualityReal)),
	fileText("Release Group", ArgTruncate, text(func(m Movie) string { return m.ReleaseGroup })),
	{Name: "Custom Formats", Scope: ScopeFile, Kind: KindList, Args: ArgFormats,
		value: func(m Movie, arg string) string { return strings.Join(filterFormats(m.CustomFormats, arg), " ") }},
	{Name: "Custom Format", Scope: ScopeFile, Kind: KindText, Args: ArgFormat,
		value: func(m Movie, arg string) string {
			if arg != "" && slices.Contains(m.CustomFormats, arg) {
				return arg
			}
			return ""
		}},
	fileText("Original Title", ArgNone, text(func(m Movie) string {
		if m.OriginalReleaseTitle != "" {
			return m.OriginalReleaseTitle
		}
		return m.OriginalFilename
	})),
	fileText("Original Filename", ArgNone, text(func(m Movie) string { return m.OriginalFilename })),

	fileText("MediaInfo Simple", ArgNone, mediaInfo(func(i MediaInfo) string {
		return joinNonEmpty(" ", i.VideoCodec, i.AudioCodec)
	})),
	fileText("MediaInfo Full", ArgNone, mediaInfo(func(i MediaInfo) string {
		audio := i.AudioCodec + languages(i.AudioLanguages, "", true)
		return joinNonEmpty(" ", i.VideoCodec, audio, languages(i.SubtitleLanguages, "", false))
	})),
	fileText("MediaInfo Video", ArgNone, mediaInfo(func(i MediaInfo) string { return i.VideoCodec })),
	fileText("MediaInfo VideoCodec", ArgNone, mediaInfo(func(i MediaInfo) string { return i.VideoCodec })),
	{Name: "MediaInfo VideoBitDepth", Scope: ScopeFile, Kind: KindNumber, Args: ArgNone,
		value: mediaInfo(func(i MediaInfo) string {
			// Radarr reports 8 when the probe gave no depth.
			return strconv.Itoa(max(i.VideoBitDepth, 8*btoi(i.VideoBitDepth <= 0)))
		})},
	fileText("MediaInfo VideoDynamicRange", ArgNone, mediaInfo(func(i MediaInfo) string { return i.VideoDynamicRange })),
	fileText("MediaInfo VideoDynamicRangeType", ArgNone, mediaInfo(func(i MediaInfo) string { return i.VideoDynamicRangeType })),
	fileText("MediaInfo Audio", ArgNone, mediaInfo(func(i MediaInfo) string { return i.AudioCodec })),
	fileText("MediaInfo AudioCodec", ArgNone, mediaInfo(func(i MediaInfo) string { return i.AudioCodec })),
	fileText("MediaInfo AudioChannels", ArgNone, mediaInfo(func(i MediaInfo) string { return i.AudioChannels })),
	languageToken("MediaInfo AudioLanguages", true, func(i MediaInfo) []string { return i.AudioLanguages }),
	languageToken("MediaInfo AudioLanguagesAll", false, func(i MediaInfo) []string { return i.AudioLanguages }),
	languageToken("MediaInfo SubtitleLanguages", false, func(i MediaInfo) []string { return i.SubtitleLanguages }),
	languageToken("MediaInfo SubtitleLanguagesAll", false, func(i MediaInfo) []string { return i.SubtitleLanguages }),
	fileText("MediaInfo 3D", ArgNone, mediaInfo(func(i MediaInfo) string {
		if i.ThreeD {
			return "3D"
		}
		return ""
	})),
}

// languageToken renders a language list as "[EN+DE]", brackets included.
// With skipEnglish, a list that is just EN renders empty.
func languageToken(name string, skipEnglish bool, get func(MediaInfo) []string) TokenDef {
	return TokenDef{Name: name, Scope: ScopeFile, Kind: KindList, Args: ArgLanguages,
		value: func(m Movie, arg string) string {
			if m.MediaInfo == nil {
				return ""
			}
			return languages(get(*m.MediaInfo), arg, skipEnglish)
		}}
}

var movieTokenIndex = func() map[string]*TokenDef {
	index := make(map[string]*TokenDef, len(movieTokens))
	for i := range movieTokens {
		def := &movieTokens[i]
		for _, name := range append([]string{def.Name}, def.Aliases...) {
			key := canonical(name)
			if _, duplicate := index[key]; duplicate {
				panic("naming: duplicate token " + name)
			}
			index[key] = def
		}
	}
	return index
}()

// MovieTokens returns the movie token definitions in display order.
func MovieTokens() []TokenDef {
	tokens := make([]TokenDef, len(movieTokens))
	copy(tokens, movieTokens)
	for i := range tokens {
		tokens[i].Aliases = append([]string(nil), tokens[i].Aliases...)
	}
	return tokens
}

func lookup(name string) *TokenDef { return movieTokenIndex[canonical(name)] }

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func positive(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func joinNonEmpty(sep string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), sep)
}

func qualityProper(m Movie) string {
	if m.QualityTitle != "" && m.QualityProper {
		return "Proper"
	}
	return ""
}

func qualityReal(m Movie) string {
	if m.QualityTitle != "" && m.QualityReal {
		return "REAL"
	}
	return ""
}

// titlePrefix is Radarr's TitlePrefixRegex: a leading article, the title, and
// any trailing parenthesised groups. Adapted from Radarr's FileNameBuilder
// (GPL-3.0); see NOTICE.arr.md.
var titlePrefix = regexp.MustCompile(`(?i)^(The|An|A) (.*?)((?: *\([^)]+\))*)$`)

// titleThe moves a leading article behind the title: "The Flash (2010)"
// becomes "Flash, The (2010)".
func titleThe(title string) string {
	return titlePrefix.ReplaceAllString(title, "$2, $1$3")
}

func cleanTitleThe(title string) string {
	if parts := titlePrefix.FindStringSubmatch(title); parts != nil {
		return strings.TrimSpace(cleanTitle(parts[2])) + ", " + parts[1] + cleanTitle(parts[3])
	}
	return cleanTitle(title)
}

// cleanTitle is Radarr's CleanTitle without the removal of diacritics: "&"
// becomes "and", "/" a space, brackets go, a lone punctuation mark between
// spaces goes, and so does an apostrophe, colon, question mark or comma that
// ends a word or starts a contraction ("Karma's" gives "Karmas").
func cleanTitle(title string) string {
	title = strings.ReplaceAll(strings.ReplaceAll(title, "&", "and"), "/", " ")
	runes := []rune(title)
	space := func(i int) bool { return i >= 0 && i < len(runes) && unicode.IsSpace(runes[i]) }
	var b strings.Builder
	for i, r := range runes {
		switch {
		case strings.ContainsRune("()[]{}", r):
			continue
		case strings.ContainsRune(",<>\\;:'\"|`’~!?@%*-_=", r) && space(i-1) && space(i+1):
			continue
		case strings.ContainsRune("'`’:?,", r) && (i+1 == len(runes) || space(i+1) || contraction(runes[i+1:])):
			continue
		}
		b.WriteRune(r)
	}
	return removeDiacritics(b.String())
}

// ligatures are the letters removeDiacritics spells out, because they do not
// decompose into a base letter and a mark.
var ligatures = strings.NewReplacer("Æ", "AE", "æ", "ae", "Œ", "OE", "œ", "oe", "Ø", "O", "ø", "o",
	"ß", "ss", "Đ", "D", "đ", "d", "Ł", "L", "ł", "l", "Þ", "TH", "þ", "th")

func removeDiacritics(text string) string {
	// Decompose, drop the marks, recompose what is left (Hangul, for one).
	return ligatures.Replace(norm.NFC.String(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(text))))
}

// The edition ordinal and acronym patterns are adapted from Radarr's
// FileNameBuilder (GPL-3.0); see NOTICE.arr.md.
var (
	editionOrdinal = regexp.MustCompile(`(?i)(?:\b|_)\d{1,3}(?:st|th|rd|nd|mm)(?:\b|_)`)
	editionAcronym = regexp.MustCompile(`(?i)(?:\b|_)(?:IMAX|3D|SDR|HDR|DV)(?:\b|_)`)
)

// edition formats edition tags as Radarr does: title case, with ordinals and
// "35mm" in lower case and IMAX, 3D, SDR, HDR and DV in upper case.
func edition(tags string) string {
	var b strings.Builder
	inWord := false
	for _, r := range strings.ToLower(tags) {
		if !inWord {
			r = unicode.ToUpper(r)
		}
		inWord = unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\''
		b.WriteRune(r)
	}
	tags = editionOrdinal.ReplaceAllStringFunc(b.String(), strings.ToLower)
	return editionAcronym.ReplaceAllStringFunc(tags, strings.ToUpper)
}

// contraction reports whether rest starts with s, m, t, ve, ll, d or re
// followed by a space.
func contraction(rest []rune) bool {
	for _, ending := range []string{"s", "m", "t", "ve", "ll", "d", "re"} {
		n := len(ending)
		if len(rest) > n && unicode.IsSpace(rest[n]) && strings.EqualFold(string(rest[:n]), ending) {
			return true
		}
	}
	return false
}

// firstCharacter is the upper-cased first character of title if that is a
// letter or a digit, else the second one, else "_".
func firstCharacter(title string) string {
	if title == "" {
		return ""
	}
	for i, r := range []rune(title) {
		if i < 2 && (unicode.IsLetter(r) || unicode.IsDigit(r)) {
			return string([]rune(removeDiacritics(string(unicode.ToUpper(r))))[:1])
		}
		if i >= 1 {
			break
		}
	}
	return "_"
}

// filterFormats applies ":A,B" (keep) or ":-A,B" (drop) to a format list.
func filterFormats(formats []string, arg string) []string {
	if arg == "" {
		return formats
	}
	names, drop := strings.CutPrefix(arg, "-")
	listed := strings.Split(names, ",")
	var kept []string
	for _, format := range formats {
		if slices.Contains(listed, format) != drop {
			kept = append(kept, format)
		}
	}
	return kept
}

// languages renders a language list with ":EN+DE" (keep, in that order) or
// ":-EN-DE" (drop) applied.
func languages(codes []string, arg string, skipEnglish bool) string {
	var list []string
	for _, code := range codes {
		code = strings.ToUpper(strings.TrimSpace(code))
		if code != "" && code != "UND" && !slices.Contains(list, code) {
			list = append(list, code)
		}
	}
	arg = strings.ToUpper(arg)
	if names, drop := strings.CutPrefix(arg, "-"); drop {
		dropped := strings.Split(names, "-")
		list = slices.DeleteFunc(list, func(code string) bool { return slices.Contains(dropped, code) })
	} else if arg != "" {
		var kept []string
		for _, code := range strings.Split(arg, "+") {
			if slices.Contains(list, code) && !slices.Contains(kept, code) {
				kept = append(kept, code)
			}
		}
		list = kept
	}
	if len(list) == 0 || skipEnglish && len(list) == 1 && list[0] == "EN" {
		return ""
	}
	return "[" + strings.Join(list, "+") + "]"
}

// ellipsis marks a value cut by ":N". Radarr writes "..."; this is one
// character so that separator collapsing and trimming leave it alone and no
// name ends in a dot.
const ellipsis = "…"

// maxPadWidth is the widest ":000" argument accepted.
const maxPadWidth = 9

// tokenArgs is a token's parsed argument.
type tokenArgs struct {
	pad      int    // zero-pad a number to this width
	truncate int    // keep this many characters from the start, or the end if negative
	filter   string // passed to the token's value function
}

var (
	languageArg  = regexp.MustCompile(`^[A-Za-z]{2,3}(\|[A-Za-z]{2,3})*$`)
	formatsArg   = regexp.MustCompile(`^-?[^,]+(,[^,]+)*$`)
	languagesArg = regexp.MustCompile(`^([A-Za-z]{2,3}(\+[A-Za-z]{2,3})*|(-[A-Za-z]{2,3})+)$`)
)

// parseArgs checks a token's argument against its arg spec. hasArgs is false
// for a token without ":".
func parseArgs(def *TokenDef, args string, hasArgs bool) (tokenArgs, bool) {
	if !hasArgs {
		return tokenArgs{}, def.Args != ArgFormat
	}
	switch def.Args {
	case ArgFormats:
		return tokenArgs{filter: args}, formatsArg.MatchString(args)
	case ArgFormat:
		return tokenArgs{filter: args}, !strings.ContainsAny(args, ",") && !strings.HasPrefix(args, "-")
	case ArgLanguages:
		return tokenArgs{filter: args}, languagesArg.MatchString(args)
	case ArgLanguage:
		return tokenArgs{filter: args}, languageArg.MatchString(args)
	case ArgTitle:
		if languageArg.MatchString(args) {
			return tokenArgs{filter: args}, true
		}
		return parseTruncate(args)
	case ArgTruncate:
		return parseTruncate(args)
	case ArgPad:
		if len(args) <= maxPadWidth && strings.Trim(args, "0") == "" {
			return tokenArgs{pad: len(args)}, true
		}
	}
	return tokenArgs{}, false
}

func parseTruncate(args string) (tokenArgs, bool) {
	digits := strings.TrimPrefix(args, "-")
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 || len(digits) > 3 || digits[0] == '0' {
		return tokenArgs{}, false
	}
	if digits != args {
		n = -n
	}
	return tokenArgs{truncate: n}, true
}

func applyArgs(value string, args tokenArgs) string {
	if value == "" {
		return value
	}
	if args.pad > len(value) {
		return strings.Repeat("0", args.pad-len(value)) + value
	}
	// As in Radarr, three of the N characters are set aside for the mark,
	// which Radarr writes "...".
	runes := []rune(value)
	switch n := args.truncate; {
	case n > 0 && len(runes) > n:
		return strings.TrimRight(string(runes[:max(n-3, 0)]), " .") + ellipsis
	case n < 0 && len(runes) > -n:
		return ellipsis + strings.TrimLeft(string(runes[len(runes)-max(-n-3, 0):]), " .")
	}
	return value
}
