package naming

import (
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// issueOrder ranks codes for issues at the same offset, in the order the
// codes are declared.
var issueOrder = []Code{
	CodeUnknownToken, CodeStrayBrace, CodeFileTokenInContainer, CodeInvalidArgs,
	CodeEmptyTemplate, CodeUnknownSlot, CodeBackslash, CodeIllegalLiteral,
	CodeTraversal, CodeMissingIdentity, CodeMissingYear, CodeControlCharacter,
}

// Validate checks a template before it is saved (IMP-061 rule 1, IMP-065). A
// template is acceptable when no issue has SeverityError. Issues are ordered
// by offset, then by code. An unknown slot is reported and then checked as
// SlotFile.
func Validate(template string, slot Slot) []Issue {
	var issues []Issue
	report := func(code Code, severity Severity, offset int, token string) {
		issues = append(issues, Issue{Code: code, Severity: severity, Offset: offset, Token: token})
	}
	if strings.TrimSpace(template) == "" {
		report(CodeEmptyTemplate, SeverityError, 0, "")
	}
	if slot != SlotContainerFolder && slot != SlotFile {
		report(CodeUnknownSlot, SeverityError, 0, "")
	}
	if len(issues) > 0 && issues[0].Code == CodeEmptyTemplate {
		return issues
	}

	identity, year, original := false, false, false
	// A component made only of literal text that cleans to nothing is "",
	// ".", "..", ":" or the like: Render would drop it.
	componentStart, literalOnly := 0, true
	var literal strings.Builder
	endComponent := func() {
		if literalOnly && cleanComponent(sanitize(literal.String(), Options{})) == "" {
			report(CodeTraversal, SeverityError, componentStart, "")
		}
		literalOnly = true
		literal.Reset()
	}
	for _, seg := range parse(template) {
		switch seg.kind {
		case segSeparator:
			if seg.text != "/" {
				report(CodeBackslash, SeverityWarning, seg.offset, seg.text)
			}
			endComponent()
			componentStart = seg.offset + 1
		case segEscape:
			literal.WriteString(seg.text)
		case segStray:
			literalOnly = false
			report(CodeStrayBrace, SeverityError, seg.offset, seg.text)
		case segLiteral:
			literal.WriteString(seg.text)
			for i, r := range seg.text {
				offset, char := seg.offset+i, string(r)
				switch {
				case r == utf8.RuneError && !strings.HasPrefix(seg.text[i:], string(utf8.RuneError)),
					stripControl(char) == "":
					report(CodeControlCharacter, SeverityError, offset, char)
				case strings.ContainsRune(`<>:"|?*`, r):
					report(CodeIllegalLiteral, SeverityWarning, offset, char)
				}
			}
		case segToken:
			literalOnly = false
			def := lookup(seg.name)
			if def == nil {
				report(CodeUnknownToken, SeverityError, seg.offset, seg.text)
				continue
			}
			identity = identity || def.Identity
			if def.Scope == ScopeFile && slot == SlotContainerFolder {
				report(CodeFileTokenInContainer, SeverityError, seg.offset, seg.text)
			}
			if _, ok := parseArgs(def, seg.args, seg.hasArgs); !ok {
				report(CodeInvalidArgs, SeverityError, seg.offset, seg.text)
			}
			switch def.Name {
			case "Release Year":
				year = true
			case "Original Title", "Original Filename":
				original = true
			}
		}
	}
	endComponent()
	// Radarr's rule: a folder needs a movie title; a file needs a title and
	// the year, or the original release name.
	switch file := slot == SlotFile; {
	case slot != SlotContainerFolder && !file:
		// An unknown slot has no rule to check.
	case !identity && !(file && original):
		report(CodeMissingIdentity, SeverityError, 0, "")
	case file && !year && !original:
		report(CodeMissingYear, SeverityError, 0, "")
	}

	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Offset != issues[j].Offset {
			return issues[i].Offset < issues[j].Offset
		}
		return slices.Index(issueOrder, issues[i].Code) < slices.Index(issueOrder, issues[j].Code)
	})
	return issues
}

// maxCustomColonBytes bounds Options.CustomColon.
const maxCustomColonBytes = 16

// ValidateOptions checks scheme options before they are saved. Render never
// fails on options: it treats an unknown mode as the default and sanitises
// the custom colon replacement.
func ValidateOptions(options Options) []Issue {
	var issues []Issue
	switch options.Colon {
	case "", ColonDelete, ColonDash, ColonSpaceDash, ColonSpaceDashSpace, ColonSmart:
	case ColonCustom:
		custom := options.CustomColon
		if len(custom) > maxCustomColonBytes || strings.ContainsAny(custom, `/\:<>"|?*`) ||
			!utf8.ValidString(custom) || stripControl(custom) != custom {
			issues = append(issues, Issue{Code: CodeInvalidCustomColon, Severity: SeverityError})
		}
	default:
		issues = append(issues, Issue{Code: CodeUnknownColonMode, Severity: SeverityError})
	}
	switch options.Illegal {
	case "", IllegalReplace, IllegalDelete:
	default:
		issues = append(issues, Issue{Code: CodeUnknownIllegalMode, Severity: SeverityError})
	}
	return issues
}

// HasErrors reports whether any issue is an error.
func HasErrors(issues []Issue) bool {
	return slices.ContainsFunc(issues, func(issue Issue) bool { return issue.Severity == SeverityError })
}
