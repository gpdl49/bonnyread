package facts

import (
	"regexp"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"golang.org/x/text/language"
)

var languageWords = regexp.MustCompile(`[\pL\pN]+`)

func languageCode(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.EqualFold(raw, "original") {
		return "original"
	}
	tag, err := language.Parse(raw)
	if err != nil || tag == language.Und {
		return ""
	}
	return strings.ToLower(tag.String())
}

func setLanguages(facts *cond.Facts, attrs releaseparser.MovieAttributes, item Item) {
	original := languageCode(item.OriginalLanguage)
	if original != "" {
		facts.OriginalLanguage = cond.Is(original)
	}
	input := attrs.Languages
	if len(facts.Languages.Value) > 0 {
		input = facts.Languages.Value
	}
	var out []string
	add := func(raw string) {
		code := languageCode(raw)
		if code == "original" {
			code = original
		}
		if code != "" && !slices.Contains(out, code) {
			out = append(out, code)
		}
	}
	for _, code := range input {
		add(code)
	}
	if attrs.Multi {
		for _, code := range item.MultiLanguages {
			add(code)
		}
	}
	if len(out) == 0 {
		if original == "" {
			out = []string{"Unknown"}
		} else {
			out = []string{original}
		}
	}
	facts.Languages = cond.Is(out)
}

// ExcludeEpisodeTitleLanguages removes a parsed language only if the release
// contains the episode name and the language disappears when that name is removed.
func ExcludeEpisodeTitleLanguages(engine releaseparser.Engine, release string, parsed []string, episodeTitles []string) []string {
	if len(episodeTitles) == 0 || len(parsed) == 0 || slices.Equal(parsed, []string{"Unknown"}) {
		return parsed
	}
	remaining := release
	for _, title := range episodeTitles {
		words := languageWords.FindAllString(title, -1)
		if len(words) == 0 {
			continue
		}
		positions := languageWords.FindAllStringIndex(remaining, -1)
		for start := 0; start+len(words) <= len(positions); start++ {
			window := positions[start : start+len(words)]
			if slices.EqualFunc(words, window, func(word string, pos []int) bool {
				return strings.EqualFold(word, remaining[pos[0]:pos[1]])
			}) {
				remaining = remaining[:window[0][0]] + " " + remaining[window[len(window)-1][1]:]
				break
			}
		}
	}
	if remaining == release {
		return parsed
	}
	stillPresent, err := engine.ParseTVLanguages(remaining)
	if err != nil {
		return parsed
	}
	return slices.DeleteFunc(slices.Clone(parsed), func(code string) bool { return !slices.Contains(stillPresent, code) })
}
