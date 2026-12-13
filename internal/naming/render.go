package naming

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const separators = " .-_"

// piece is one literal or one rendered token of a component.
type piece struct {
	prefix, value, suffix string
	// token is the template text of a truncatable token, or empty.
	token string
	// required is set for a Required token.
	required bool
}

func (p piece) String() string {
	if p.value == "" {
		return ""
	}
	return p.prefix + p.value + p.suffix
}

// Render renders a movie template to a root-relative path. See the package
// documentation for the contract. A slot other than SlotContainerFolder is
// rendered as SlotFile.
func Render(template string, ctx Context) (string, []Warning) {
	var warnings []Warning
	warn := func(code Code, component int, token string) {
		warnings = append(warnings, Warning{Code: code, Component: component, Token: token})
	}

	// The custom colon replacement is cleaned once; sanitize handles the rest.
	ctx.Options.CustomColon = strings.ReplaceAll(stripControl(ctx.Options.CustomColon), ":", "")

	components := [][]piece{nil}
	// required[i] is set when component i has a Required token. Dropping such
	// a component would file one movie's path under another's.
	required := []bool{false}
	for _, seg := range parse(template) {
		index := len(components) - 1
		var p piece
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
			if def := lookup(seg.name); def != nil && def.Required {
				required[index] = true
			}
		}
		components[index] = append(components[index], p)
	}

	extension := ""
	invalidExtension := false
	if ctx.Slot != SlotContainerFolder && ctx.Extension != "" {
		if validExtension(ctx.Extension) {
			extension = ctx.Extension
		} else {
			invalidExtension = true
		}
	}
	last := len(components) - 1
	for last >= 0 && cleanComponent(join(components[last])) == "" {
		last--
	}

	failed := invalidExtension
	var names []string
	for index, pieces := range components {
		limit := MaxComponentBytes
		if index == last {
			limit -= len(extension)
		}
		name := cleanComponent(join(pieces))
		if escaped, ok := escapeReserved(name); ok {
			name = escaped
			warn(CodeReservedName, index, "")
		}
		if len(name) > limit {
			if longest := longestTruncatable(pieces); longest >= 0 {
				pieces[longest].value = cutBytes(pieces[longest].value, len(pieces[longest].value)-(len(name)-limit))
				warn(CodeTokenShortened, index, pieces[longest].token)
				// A required value cut to nothing no longer names the movie.
				failed = failed || pieces[longest].required && strings.Trim(pieces[longest].value, separators) == ""
				name = cleanComponent(join(pieces))
				if escaped, ok := escapeReserved(name); ok {
					name = escaped
				}
			}
		}
		if len(name) > limit {
			warn(CodeComponentTruncated, index, "")
			name = cleanComponent(cutBytes(name, limit))
		}
		if name == "" {
			warn(CodeEmptyComponent, index, "")
			// Dropping the last component of a file template would turn
			// the folder name into the file name.
			failed = failed || required[index] || index == len(components)-1 && ctx.Slot != SlotContainerFolder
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
	def := lookup(seg.name)
	if def == nil {
		warn(CodeUnknownToken)
		return piece{value: sanitize(seg.text, ctx.Options)}
	}
	if def.Scope == ScopeFile && ctx.Slot == SlotContainerFolder {
		warn(CodeFileTokenInContainer)
		return piece{}
	}
	value := stripControl(def.value(ctx.Movie))
	if seg.hasArgs {
		if args, ok := parseArgs(def, seg.args); ok {
			value = applyArgs(value, args)
		} else {
			warn(CodeInvalidArgs)
		}
	}
	value = sanitize(value, ctx.Options)
	if strings.TrimSpace(value) == "" {
		if def.Required {
			warn(CodeMissingValue)
		}
		return piece{}
	}
	if sep := nameSeparator(seg.name); sep != 0 && sep != ' ' {
		value = strings.ReplaceAll(value, " ", string(sep))
	}
	switch nameCase(seg.name) {
	case caseLower:
		value = strings.ToLower(value)
	case caseUpper:
		value = strings.ToUpper(value)
	}
	p := piece{prefix: seg.prefix, value: value, suffix: seg.suffix, required: def.Required}
	if def.Truncatable {
		p.token = seg.text
	}
	return p
}

func join(pieces []piece) string {
	var b strings.Builder
	for _, p := range pieces {
		b.WriteString(p.String())
	}
	return b.String()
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
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), unicode.In(r, unicode.Zl, unicode.Zp):
			return -1
		case unicode.Is(unicode.Zs, r):
			return ' '
		}
		return r
	}, strings.ToValidUTF8(text, ""))
}

// cleanComponent removes empty bracket pairs, collapses repeated separators
// and trims separators from both ends. It is linear in the length of name.
func cleanComponent(name string) string {
	return strings.Trim(collapseSeparators(removeEmptyBrackets(name)), separators)
}

func collapseSeparators(name string) string {
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if i > 0 && name[i] == name[i-1] && isSeparator(name[i]) {
			continue
		}
		b.WriteByte(name[i])
	}
	return b.String()
}

// removeEmptyBrackets removes "()" and "[]" pairs holding nothing but
// spaces, including pairs that become empty when an inner pair is removed.
func removeEmptyBrackets(name string) string {
	out := make([]byte, 0, len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if open := openingBracket(c); open != 0 {
			end := len(out)
			for end > 0 && out[end-1] == ' ' {
				end--
			}
			if end > 0 && out[end-1] == open {
				out = out[:end-1]
				continue
			}
		}
		out = append(out, c)
	}
	return string(out)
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
	return stem + "_" + name[len(stem):], true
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
