// Package titlekey normalizes catalogue names and titles parsed from releases.
package titlekey

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var numericPercent = regexp.MustCompile(`(\b[0-9]+)%`)
var foldCase = cases.Fold()

// Key follows the pinned Arr parsers' title matching rules: preserve numeric
// titles, ignore punctuation and interior articles, and fold accents.
func Key(title string) string {
	title = foldCase.String(strings.TrimSpace(title))
	if _, err := strconv.ParseInt(title, 10, 64); err == nil {
		return title
	}
	title = numericPercent.ReplaceAllString(title, "${1}percent")
	words := strings.FieldsFunc(withoutApostrophes(foldAccents(title)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	var key strings.Builder
	for i, word := range words {
		if i > 0 && i < len(words)-1 {
			switch word {
			case "a", "an", "the", "and", "or", "of":
				// Keep single letters adjacent to other single letters in acronyms.
				if word != "a" || !singleLetter(words[i-1]) || !singleLetter(words[i+1]) {
					continue
				}
			}
		}
		key.WriteString(word)
	}
	return key.String()
}

func singleLetter(word string) bool {
	for _, r := range word {
		return word == string(r) && unicode.IsLetter(r)
	}
	return false
}

// MatchSeries accepts the catalogue name with its own premiere year appended.
func MatchSeries(releaseTitle, catalogueTitle string, year int) bool {
	key := Key(catalogueTitle)
	releaseKey := Key(releaseTitle)
	return key != "" && (releaseKey == key || year > 0 && releaseKey == key+strconv.Itoa(year))
}

// SearchText implements Arr's clean scene-title query, using spaces for
// separators so the query encoder can apply the transport's escaping.
func SearchText(title string) string {
	title = strings.TrimSpace(title)
	if len(title) >= 4 && strings.EqualFold(title[:4], "the ") {
		title = title[4:]
	}
	title = withoutApostrophes(strings.ReplaceAll(strings.ReplaceAll(title, "&", "and"), ".", ""))
	return strings.Join(strings.FieldsFunc(foldAccents(title), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_'
	}), " ")
}

func withoutApostrophes(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\'', '`', '´', '‘', '’':
			return -1
		}
		return r
	}, s)
}

func foldAccents(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return r
	}, norm.NFD.String(s))
}

// SplitSeriesYear recognizes a year suffix without treating numeric names
// such as 1899 as an empty series name.
func SplitSeriesYear(name string) (string, int) {
	name = strings.TrimRight(name, " ._)-")
	if len(name) < 6 {
		return name, 0
	}
	start := len(name) - 4
	if !strings.ContainsRune(" ._(-", rune(name[start-1])) {
		return name, 0
	}
	year, err := strconv.Atoi(name[start:])
	base := strings.TrimRight(name[:start], " ._(-")
	if err != nil || year < 1800 || year > 2199 || base == "" {
		return name, 0
	}
	return base, year
}
