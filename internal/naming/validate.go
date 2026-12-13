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
	CodeTraversal, CodeMissingIdentity, CodeControlCharacter,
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

	identity := false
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
				case r == '\\':
					report(CodeBackslash, SeverityError, offset, char)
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
			if seg.hasArgs {
				if _, ok := parseArgs(def, seg.args); !ok {
					report(CodeInvalidArgs, SeverityError, seg.offset, seg.text)
				}
			}
		}
	}
	endComponent()
	if !identity {
		report(CodeMissingIdentity, SeverityError, 0, "")
	}

	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Offset != issues[j].Offset {
			return issues[i].Offset < issues[j].Offset
		}
		return slices.Index(issueOrder, issues[i].Code) < slices.Index(issueOrder, issues[j].Code)
	})
	return issues
}

// HasErrors reports whether any issue is an error.
func HasErrors(issues []Issue) bool {
	return slices.ContainsFunc(issues, func(issue Issue) bool { return issue.Severity == SeverityError })
}
