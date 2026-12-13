package naming

import (
	"strconv"
	"strings"
	"unicode"
)

// movieTokens is the movie TokenSet of this increment: a representative part
// of Radarr's tokens (docs/analysis/radarr.md §3.6). MediaInfo, translations,
// collection variants and "{Custom Format:Name}" are not in it yet.
var movieTokens = []TokenDef{
	{Name: "Movie Title", Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate, Truncatable: true, Required: true, Identity: true,
		value: func(m Movie) string { return m.Title }},
	{Name: "Movie TitleThe", Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate, Truncatable: true, Required: true, Identity: true,
		value: func(m Movie) string { return titleThe(m.Title) }},
	{Name: "Movie CleanTitle", Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate, Truncatable: true, Required: true, Identity: true,
		value: func(m Movie) string { return cleanTitle(m.Title) }},
	{Name: "Movie CleanTitleThe", Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate, Truncatable: true, Required: true, Identity: true,
		value: func(m Movie) string { return titleThe(cleanTitle(m.Title)) }},
	{Name: "Movie TitleFirstCharacter", Scope: ScopeContainer, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string { return firstCharacter(titleThe(m.Title)) }},
	{Name: "Movie OriginalTitle", Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate, Truncatable: true,
		value: func(m Movie) string { return m.OriginalTitle }},
	{Name: "Movie Collection", Scope: ScopeContainer, Kind: KindText, Args: ArgTruncate, Truncatable: true,
		value: func(m Movie) string { return m.Collection }},
	{Name: "Movie Certification", Scope: ScopeContainer, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string { return m.Certification }},
	{Name: "Release Year", Scope: ScopeContainer, Kind: KindNumber, Args: ArgPad,
		value: func(m Movie) string { return positive(m.Year) }},
	{Name: "ImdbId", Scope: ScopeContainer, Kind: KindText, Args: ArgNone, Identity: true,
		value: func(m Movie) string { return m.IMDbID }},
	{Name: "TmdbId", Scope: ScopeContainer, Kind: KindNumber, Args: ArgPad, Identity: true,
		value: func(m Movie) string { return positive(m.TMDbID) }},

	{Name: "Edition Tags", Scope: ScopeFile, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string { return m.EditionTags }},
	{Name: "Quality Title", Scope: ScopeFile, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string { return m.QualityTitle }},
	{Name: "Quality Full", Scope: ScopeFile, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string {
			if m.QualityTitle == "" || m.QualityRevision == "" {
				return m.QualityTitle
			}
			return m.QualityTitle + " " + m.QualityRevision
		}},
	{Name: "Release Group", Scope: ScopeFile, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string { return m.ReleaseGroup }},
	{Name: "Custom Formats", Scope: ScopeFile, Kind: KindList, Args: ArgNone,
		value: func(m Movie) string { return strings.Join(m.CustomFormats, " ") }},
	{Name: "Original Title", Scope: ScopeFile, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string { return m.OriginalReleaseTitle }},
	{Name: "Original Filename", Scope: ScopeFile, Kind: KindText, Args: ArgNone,
		value: func(m Movie) string { return m.OriginalFilename }},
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

func positive(n int) string {
	if n <= 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// titleThe moves a leading article to the end: "The Quiet Harbour" becomes
// "Quiet Harbour, The".
func titleThe(title string) string {
	for _, article := range []string{"the ", "an ", "a "} {
		if len(title) > len(article) && strings.EqualFold(title[:len(article)], article) {
			if rest := strings.TrimSpace(title[len(article):]); rest != "" {
				return rest + ", " + title[:len(article)-1]
			}
		}
	}
	return title
}

const cleanTitleRemoved = ",<>;:'\"|`~!?@$%^*=()[]{}"

// cleanTitle approximates Radarr's CleanTitle. It does not remove diacritics.
func cleanTitle(title string) string {
	title = strings.ReplaceAll(title, "&", "and")
	title = strings.Map(func(r rune) rune {
		switch {
		case r == '/' || r == '\\':
			return ' '
		case strings.ContainsRune(cleanTitleRemoved, r):
			return -1
		}
		return r
	}, title)
	return strings.Join(strings.Fields(title), " ")
}

func firstCharacter(title string) string {
	for _, r := range title {
		switch {
		case unicode.IsLetter(r):
			return string(unicode.ToUpper(r))
		case unicode.IsDigit(r):
			return "#"
		}
		return "_"
	}
	return ""
}

// ellipsis ends a value cut by ":N". It is one character so that separator
// collapsing and trimming leave it alone.
const ellipsis = "…"

// maxPadWidth is the widest ":000" argument accepted.
const maxPadWidth = 9

// tokenArgs is a token's parsed argument.
type tokenArgs struct {
	pad      int // zero-pad a number to this width
	truncate int // cut text to this many characters
}

// parseArgs checks args against the token's arg spec.
func parseArgs(def *TokenDef, args string) (tokenArgs, bool) {
	if args == "" || len(args) > maxPadWidth {
		return tokenArgs{}, false
	}
	n, zeros := 0, true
	for i := 0; i < len(args); i++ {
		c := args[i]
		if c < '0' || c > '9' {
			return tokenArgs{}, false
		}
		zeros = zeros && c == '0'
		n = n*10 + int(c-'0')
	}
	switch def.Args {
	case ArgPad:
		if zeros {
			return tokenArgs{pad: len(args)}, true
		}
	case ArgTruncate:
		if !zeros && args[0] != '0' && len(args) <= 3 {
			return tokenArgs{truncate: n}, true
		}
	}
	return tokenArgs{}, false
}

func applyArgs(value string, args tokenArgs) string {
	if value == "" {
		return value
	}
	if args.pad > len(value) {
		return strings.Repeat("0", args.pad-len(value)) + value
	}
	if args.truncate > 0 {
		runes := []rune(value)
		if len(runes) > args.truncate {
			return strings.TrimRight(string(runes[:args.truncate-1]), " ") + ellipsis
		}
	}
	return value
}
