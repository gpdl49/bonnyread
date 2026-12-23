// SPDX-License-Identifier: GPL-3.0-or-later
//
// Adapted from Sonarr's LanguageParser.ParseLanguages. See NOTICE.arr.md.

package tv

import (
	"slices"
	"strings"
)

const languagesOnly = `(?<en>\b(?:ing|eng)\b)|(?<it>\b(?:ita|italian)\b)|(?<de>(?:swiss)?german\b|videomann|ger[. ]dub|\bger\b)|(?<nl>flemish)|(?<el>greek)|(?<fr>(?:_|\b)(?:FR|VF|VF2|VFF|VFI|VFQ|TRUEFRENCH|FRENCH|FRE|FRA)(?:_|\b))|(?<ru>\b(?:rus|ru)\b)|(?<hu>\b(?:HUNDUB|HUN)\b)|(?<he>\bHebDub\b)|(?<pl>\b(?:PL\W?DUB|DUB\W?PL|LEK\W?PL|PL\W?LEK)\b)|(?<zh>\[(?:CH[ST]|BIG5|GB)\]|简|繁|字幕|国语音轨[.+])|(?<bg>\bbgaudio\b)|(?<es>\b(?:español|castellano|esp|spa(?!\(Latino\)))\b)|(?<uk>\b(?:\dx?)?(?:ukr))|(?<th>\b(?:THAI)\b)|(?<ro>\b(?:RoDubbed|ROMANIAN)\b)|(?<ca>[-,. ]cat[. ](?:DD|subs)|\b(?:catalan|catalán)\b)|(?<lv>\b(?:lat|lav|lv)\b)|(?<tr>\b(?:tur)\b)|(?<ur>\burdu\b)|(?<rm>\b(?:romansh|rumantsch|romansch)\b)|(?<ka>\b(?:geo|ka|kat|georgian)\b)|(?<ja>\(JA\)|JAP|JPN)|(?<pt>[_. ]por[_. ])|(?<original>\b(?:orig|original)\b)`

var (
	languageSeriesPrefix   = ignoreCase(`.*?[_. ](S\d{2}(?:E\d{2,4})*[_. ].*)`)
	languageTag            = ignoreCase(`(?:` + languagesOnly + `)(?!(?:[-_. ](?:` + strings.ReplaceAll(languagesOnly, "(?<", "(?<x") + `))*[-_. ]subs?)`)
	germanDualLanguage     = ignoreCase(`(?<!WEB[-_. ]?)\bDL\b`)
	germanMultiLanguage    = ignoreCase(`\bML\b`)
	caseSensitiveLanguage  = caseSensitive(`(?:(?i)(?<!SUB[\W|_|^]))(?:(?<lt>\bLT\b)|(?<cs>\bCZ\b)|(?<pl>\bPL\b)|(?<bg>\bBG\b)|(?<sk>\bSK\b)|(?<de>\bDE\b))(?:(?i)(?![\W|_|^]SUB))`)
	languageTagGroups      = []string{"en", "it", "de", "nl", "el", "fr", "ru", "hu", "he", "pl", "zh", "bg", "es", "uk", "th", "ro", "ca", "lv", "tr", "ur", "rm", "ka", "ja", "pt"}
	caseSensitiveGroups    = []string{"lt", "cs", "pl", "bg", "sk", "de"}
	languageNameSubstrings = []struct{ code, names string }{
		{"es", "spanish latino"}, {"da", "danish"}, {"nl", "dutch"}, {"ja", "japanese"}, {"is", "icelandic"},
		{"zh", "mandarin cantonese chinese"}, {"ko", "korean"}, {"ru", "russian"}, {"pl", "polish"},
		{"vi", "vietnamese"}, {"sv", "swedish"}, {"no", "norwegian"}, {"fi", "finnish"}, {"tr", "turkish"},
		{"pt", "portuguese brazilian dublado"}, {"hu", "hungarian"}, {"he", "hebrew"}, {"ar", "arabic"},
		{"hi", "hindi"}, {"ml", "malayalam"}, {"uk", "ukrainian"}, {"bg", "bulgarian"}, {"sk", "slovak"},
		{"lv", "latvian"}, {"az", "azerbaijani azerbaijan"}, {"uz", "uzbek uzbekistan"}, {"en", "english"},
	}
)

// ParseLanguages reads the languages Sonarr detects in a release name as ISO
// 639-1 codes, or Unknown. Sonarr's Brazilian Portuguese, Latin American
// Spanish and Flemish fold into pt, es and nl. Original is a profile policy
// value, not an observation, so it is not reported.
func ParseLanguages(title string) ([]string, error) {
	if len(title) > maxTitleBytes {
		return nil, ErrInvalidTitle
	}
	m := &matcher{}
	if m.find(languageSeriesPrefix, title) != nil {
		title = m.replace(languageSeriesPrefix, title, "$1")
	}
	lower := strings.ToLower(title)
	var languages []string
	add := func(code string) {
		if !slices.Contains(languages, code) {
			languages = append(languages, code)
		}
	}
	for _, entry := range languageNameSubstrings {
		for _, name := range strings.Fields(entry.names) {
			if strings.Contains(lower, name) {
				add(entry.code)
				break
			}
		}
	}
	if match := m.find(caseSensitiveLanguage, title); match != nil {
		for _, code := range caseSensitiveGroups {
			if group(match, code) != nil {
				add(code)
			}
		}
	}
	for _, match := range m.all(languageTag, title) {
		for _, code := range languageTagGroups {
			if group(match, code) != nil {
				add(code)
			}
		}
	}
	if m.err != nil {
		return nil, m.err
	}
	if len(languages) == 0 {
		languages = []string{"Unknown"}
	}
	if len(languages) == 1 && languages[0] == "de" && m.find(germanDualLanguage, title) == nil && m.find(germanMultiLanguage, title) != nil {
		languages = append(languages, "en") // ML adds English alongside the original.
	}
	if m.err != nil {
		return nil, m.err
	}
	slices.Sort(languages)
	return languages, nil
}
