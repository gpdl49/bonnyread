package naming

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const separators = " .-_"

// piece is one literal or one rendered token of a component.
type piece struct {
	prefix, value, suffix string
	firstTitle, lastTitle string
	// token is the template text of a truncatable token, or empty.
	token string
	// required is set for a Required token.
	required bool
	// literal is set for template text. Its "-" and "_" are trimmed from the
	// ends of a component; those of a token value are kept.
	literal bool
}

func (p piece) String() string {
	if p.value == "" {
		return ""
	}
	return p.prefix + p.value + p.suffix
}

// Render renders a template to a root-relative path. See the package
// documentation for the contract. A slot other than SlotContainerFolder is
// rendered as SlotFile.
func Render(template string, ctx Context) (string, []Warning) {
	var warnings []Warning
	warn := func(code Code, component int, token string) {
		warnings = append(warnings, Warning{Code: code, Component: component, Token: token})
	}

	// The custom colon replacement is cleaned once; sanitize handles the rest.
	ctx.Options.CustomColon = strings.ReplaceAll(stripControl(ctx.Options.CustomColon), ":", "")

	segments := parse(template)
	// As in Radarr, the original file name only stands in for a whole
	// template: next to other tokens it would repeat them.
	tokens := 0
	for _, seg := range segments {
		if seg.kind == segToken {
			tokens++
		}
	}
	if tokens > 1 && ctx.TV == nil {
		ctx.Movie.OriginalFilename = ""
	}

	if ctx.TV != nil {
		tv := orderedTV(*ctx.TV)
		ctx.TV = &tv
		if !isContainer(ctx.Slot) {
			expandTVGroups(template, segments, tv, ctx.Options.RangeStyle)
		}
	}

	components := [][]piece{nil}
	// required[i] is set when component i has a Required token. Dropping such
	// a component would file one movie's path under another's.
	required := []bool{false}
	for _, seg := range segments {
		index := len(components) - 1
		p := piece{literal: true}
		switch seg.kind {
		case segSeparator:
			components = append(components, nil)
			required = append(required, false)
			continue
		case segLiteral:
			p.value = sanitize(seg.text, ctx.Options)
		case segEscape:
			p.value = seg.text
		case segStray:
			warn(CodeStrayBrace, index, seg.text)
			p.value = seg.text
		case segToken:
			p = renderToken(seg, ctx, func(code Code) { warn(code, index, seg.text) })
			if def := lookupToken(seg.name, ctx.TV != nil); def != nil && def.Required {
				required[index] = true
			}
		}
		components[index] = append(components[index], p)
	}

	extension := ""
	invalidExtension := false
	if !isContainer(ctx.Slot) && ctx.Extension != "" {
		if validExtension(ctx.Extension) {
			extension = ctx.Extension
		} else {
			invalidExtension = true
		}
	}
	last := len(components) - 1
	if ctx.preserveMovieSpelling {
		if invalidExtension {
			warn(CodeInvalidExtension, -1, "")
		}
		if invalidExtension || ctx.Movie.Title == "" || ctx.Movie.Year < 1 {
			warn(CodeEmptyPath, -1, "")
			return "", warnings
		}
		names := make([]string, len(components))
		for i, pieces := range components {
			var name strings.Builder
			for _, p := range pieces {
				name.WriteString(p.String())
			}
			if i == last {
				name.WriteString(extension)
			}
			if name.Len() > MaxComponentBytes {
				warn(CodeEmptyPath, -1, "")
				return "", warnings
			}
			names[i] = name.String()
		}
		return strings.Join(names, "/"), warnings
	}
	for last >= 0 && cleanPieces(components[last]) == "" {
		last--
	}

	failed := invalidExtension
	var names []string
	for index, pieces := range components {
		limit := MaxComponentBytes
		if index == last {
			limit -= len(extension)
		}
		name := cleanPieces(pieces)
		reserved := false
		escape := func() {
			if escaped, ok := escapeReserved(name); ok {
				name = escaped
				if !reserved {
					warn(CodeReservedName, index, "")
				}
				reserved = true
			}
		}
		escape()
		for i := range pieces {
			p := &pieces[i]
			if len(name) <= limit || p.firstTitle == "" {
				continue
			}
			p.value = shortenEpisodeTitle(p.firstTitle, p.lastTitle, len(p.value)-(len(name)-limit), true)
			warn(CodeTokenShortened, index, p.token)
			p.token = ""
			name = cleanPieces(pieces)
			escape()
		}
		if len(name) > limit {
			if longest := longestTruncatable(pieces); longest >= 0 {
				pieces[longest].value = cutBytes(pieces[longest].value, len(pieces[longest].value)-(len(name)-limit))
				warn(CodeTokenShortened, index, pieces[longest].token)
				// A required value cut to nothing no longer names the movie.
				failed = failed || pieces[longest].required && strings.Trim(pieces[longest].value, separators) == ""
				name = cleanPieces(pieces)
				escape()
			}
		}
		if len(name) > limit {
			warn(CodeComponentTruncated, index, "")
			// The cut text is trimmed as template text, which can uncover a
			// reserved name ("_CON." loses its "_"), and escaping one adds
			// a byte, so cut and escape until both hold.
			for range 4 {
				name = cleanComponent(cutBytes(name, limit))
				escape()
				if len(name) <= limit {
					break
				}
			}
			if _, still := escapeReserved(name); still || len(name) > limit {
				name, failed = "", true
			}
		}
		if name == "" {
			warn(CodeEmptyComponent, index, "")
			// Dropping the last component of a file template would turn
			// the folder name into the file name.
			failed = failed || required[index] || index == len(components)-1 && !isContainer(ctx.Slot)
			continue
		}
		if index == last {
			name += extension
		}
		names = append(names, name)
	}

	if invalidExtension {
		warn(CodeInvalidExtension, -1, "")
	}
	if failed || len(names) == 0 {
		warn(CodeEmptyPath, -1, "")
		return "", warnings
	}
	return strings.Join(names, "/"), warnings
}

func renderToken(seg segment, ctx Context, warn func(Code)) piece {
	def := lookupToken(seg.name, ctx.TV != nil)
	if def == nil {
		warn(CodeUnknownToken)
		return piece{value: sanitize(seg.wrapper+seg.text, ctx.Options), literal: true}
	}
	if !allowsScope(ctx.Slot, def.Scope) {
		warn(CodeFileTokenInContainer)
		return piece{}
	}
	args, ok := parseArgs(def, seg.args, seg.hasArgs)
	if !ok {
		// The argument is ignored; a token that cannot do without one
		// ("{Custom Format}") then has no value.
		warn(CodeInvalidArgs)
		args = tokenArgs{}
	}
	var value, first, last string
	if def.episodeTitle != nil {
		titles, join := def.episodeTitle(ctx.TV.Episodes)
		if len(titles) != 0 {
			first = strings.TrimSpace(stripControl(titles[0]))
			if len(titles) > 1 {
				last = strings.TrimSpace(stripControl(titles[len(titles)-1]))
			}
			value = strings.TrimSpace(stripControl(strings.Join(titles, join)))
			if args.truncate > 0 && utf8.RuneCountInString(value) > args.truncate {
				value = shortenEpisodeTitle(first, last, args.truncate, false)
			} else {
				value = applyArgs(value, args)
			}
			for _, title := range []*string{&first, &last} {
				*title = formatTokenValue(*title, seg.name, ctx.Options)
			}
		}
	} else {
		value = def.value(ctx, args)
		if ctx.preserveMovieSpelling {
			return piece{prefix: seg.prefix, value: value, suffix: seg.suffix}
		}
		value = applyArgs(strings.TrimSpace(stripControl(value)), args)
	}
	value = formatTokenValue(value, seg.name, ctx.Options)
	if strings.TrimSpace(value) == "" {
		if def.Required {
			warn(CodeMissingValue)
		}
		return piece{}
	}
	p := piece{prefix: seg.prefix, value: value, suffix: seg.suffix, required: def.Required,
		firstTitle: first, lastTitle: last}
	// A wrapper is an affix: it disappears with an empty value.
	p.prefix = seg.wrapper + p.prefix
	if def.Truncatable {
		p.token = seg.text
	}
	return p
}

func formatTokenValue(value, name string, options Options) string {
	switch nameCase(name) {
	case caseLower:
		value = strings.ToLower(value)
	case caseUpper:
		value = strings.ToUpper(value)
	}
	if sep := nameSeparator(name); sep != 0 && sep != ' ' {
		value = strings.ReplaceAll(value, " ", string(sep))
	}
	// Sanitising comes after the separator, as in Radarr.
	return sanitize(value, options)
}

// cleanPieces joins and cleans the pieces of one component.
func cleanPieces(pieces []piece) string {
	var text []byte
	var soft []bool
	add := func(part string, isSoft bool) {
		text = append(text, part...)
		for range len(part) {
			soft = append(soft, isSoft)
		}
	}
	for _, p := range pieces {
		if p.value == "" {
			continue
		}
		add(p.prefix, true)
		add(p.value, p.literal)
		add(p.suffix, true)
	}
	return clean(text, soft)
}

// longestTruncatable returns the index of the truncatable token with the
// longest value, the first one on a tie, or -1.
func longestTruncatable(pieces []piece) int {
	longest := -1
	for i, p := range pieces {
		if p.token != "" && p.value != "" && (longest < 0 || len(p.value) > len(pieces[longest].value)) {
			longest = i
		}
	}
	return longest
}

// cutBytes cuts s to at most limit bytes on a character boundary.
func cutBytes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

// sanitize makes a value or literal safe inside one path component: it drops
// invalid UTF-8, control and bidirectional-control characters, turns every
// Unicode space into " ", and replaces colons and illegal
// characters, "/" and "\" included. options.CustomColon must already be free of
// colons and control characters.
func sanitize(text string, options Options) string {
	text = stripControl(text)
	switch options.Colon {
	case ColonDelete:
		text = strings.ReplaceAll(text, ":", "")
	case ColonDash:
		text = strings.ReplaceAll(text, ":", "-")
	case ColonSpaceDash:
		text = strings.ReplaceAll(text, ":", " -")
	case ColonSpaceDashSpace:
		text = strings.ReplaceAll(text, ":", " - ")
	case ColonCustom:
		text = strings.ReplaceAll(text, ":", options.CustomColon)
	default:
		text = strings.ReplaceAll(text, ": ", " - ")
		text = strings.ReplaceAll(text, ":", "-")
	}
	replace := options.Illegal != IllegalDelete
	return strings.Map(func(r rune) rune {
		switch r {
		case '\\', '/':
			if replace {
				return '+'
			}
		case '?':
			if replace {
				return '!'
			}
		case '*':
			if replace {
				return '-'
			}
		case '<', '>', '|', '"':
		default:
			return r
		}
		return -1
	}, text)
}

func stripControl(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\u200c' || r == '\u200d':
			// Joiners shape Persian, Indic and emoji text.
		case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Bidi_Control):
			return -1
		case unicode.Is(unicode.Zs, r):
			return ' '
		}
		return r
	}, norm.NFC.String(strings.ToValidUTF8(text, "")))
}

// cleanComponent cleans a component made of template text only.
func cleanComponent(name string) string {
	soft := make([]bool, len(name))
	for i := range soft {
		soft[i] = true
	}
	return clean([]byte(name), soft)
}

// clean removes empty "()" and "[]" pairs (also those that become empty when
// an inner pair goes), collapses runs of one separator character, and trims
// the ends: spaces and dots always, "-" and "_" only where soft, which marks
// template text as opposed to a token value. It is linear in len(text) and
// reuses both slices.
func clean(text []byte, soft []bool) string {
	n := 0
	for i, c := range text {
		if open := openingBracket(c); open != 0 {
			end := n
			for end > 0 && text[end-1] == ' ' {
				end--
			}
			if end > 0 && text[end-1] == open {
				n = end - 1
				continue
			}
		}
		text[n], soft[n] = c, soft[i]
		n++
	}
	text, soft = text[:n], soft[:n]

	n = 0
	for i, c := range text {
		if n > 0 && c == text[n-1] && isSeparator(c) {
			// Keep the run hard if any of it came from a value.
			soft[n-1] = soft[n-1] && soft[i]
			continue
		}
		text[n], soft[n] = c, soft[i]
		n++
	}
	text, soft = text[:n], soft[:n]

	trimmable := func(i int) bool {
		c := text[i]
		return c == ' ' || c == '.' || soft[i] && (c == '-' || c == '_')
	}
	start, end := 0, len(text)
	for start < end && trimmable(start) {
		start++
	}
	for end > start && trimmable(end-1) {
		end--
	}
	// A joiner at an edge joins nothing and would make an invisible name.
	name := string(text[start:end])
	for {
		trimmed := strings.Trim(strings.Trim(name, "\u200c\u200d"), " .")
		if trimmed == name {
			return name
		}
		name = trimmed
	}
}

func openingBracket(closing byte) byte {
	switch closing {
	case ')':
		return '('
	case ']':
		return '['
	}
	return 0
}

// escapeReserved appends "_" to the text before the first dot when that text
// is a Windows device name.
func escapeReserved(name string) (string, bool) {
	stem := name
	if dot := strings.IndexByte(name, '.'); dot >= 0 {
		stem = name[:dot]
	}
	stem = strings.TrimRight(stem, " ")
	if !reservedName(stem) {
		return name, false
	}
	// Radarr turns the dot after the name into "_": "Con.Game" is "Con_Game".
	return stem + "_" + strings.TrimPrefix(name[len(stem):], "."), true
}

func reservedName(stem string) bool {
	stem = strings.ToUpper(stem)
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, device := range []string{"COM", "LPT"} {
		if rest, ok := strings.CutPrefix(stem, device); ok {
			switch rest {
			case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
				return true
			}
		}
	}
	return false
}

func validExtension(extension string) bool {
	if len(extension) < 2 || len(extension) > 17 || extension[0] != '.' {
		return false
	}
	for i := 1; i < len(extension); i++ {
		if !isAlnum(extension[i]) {
			return false
		}
	}
	return true
}
