// Package movie parses release names for movie searches.
package movie

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
)

// MaxTitleBytes bounds work across the cascade. Titles longer than this are
// rejected as a whole, so truncation cannot turn a malformed release into a match.
const MaxTitleBytes = 4096

var ErrInvalidTitle = errors.New("release title exceeds the size limit or is invalid UTF-8")
var ErrMatchTimeout = errors.New("movie release pattern match timed out")

// Release contains the structure and metadata found in a movie release name.
// Zero years, IDs, and resolution and empty strings indicate absent values.
type Release struct {
	Title           string
	AlternateTitles []string
	Year            int
	SecondaryYear   int
	Editions        []string
	IMDbID          string
	TMDbID          int
	Attributes      Attributes
	// Rejected reports that Radarr's ParseMovieTitle would return no result:
	// the title fails its pre-parse validation (password yEnc posts, no
	// letter or digit, hashed names) or none of its title rules match. The
	// yearless fallbacks below still fill the other fields of a rejected
	// release, so attribute observations stay available.
	Rejected bool
}

type Attributes struct {
	Source             string
	Resolution         int
	ResolutionInferred bool
	Modifier           string
	Codec              string
	HDR                []string
	Languages          []string
	Multi              bool
	Group              string
	Revision           Revision
	Hash               string
	HardcodedSubs      []string
	Obfuscated         bool
	Extra              bool // Sample or trailer.
	Episodic           bool // Episode, season or daily date markers.
}

type Revision struct {
	Real     int  `json:"real"`
	Version  int  `json:"version"`
	IsRepack bool `json:"is_repack"`
}

// Radarr reads underscores as spaces, so they never form title acronyms.
var releaseSeparators = strings.NewReplacer("_", " ", "【", "[", "】", "]")
var titleSeparators = strings.NewReplacer(".", " ", "_", " ")

var (
	movieStructure       = []*regexp2.Regexp{trackerLanguage, editionBeforeYear, parenthesizedYear, plainYear, trackerMarker, bracketYear, openBracketYear}
	animeStructure       = append([]*regexp2.Regexp{parenthesizedYear, animeYear}, movieStructure...)
	hashedAnimeStructure = append([]*regexp2.Regexp{parenthesizedYear, animeYear, animeVersion, animeInfo}, movieStructure...)
)

// Parse runs the ordered movie cascade and reads attributes from the metadata
// suffix. A yearless result may still carry title and attribute observations.
func Parse(title string) (Release, error) {
	return parse(title, mode{})
}

// ParseFolder parses a folder name as Radarr's ParseMovieTitle does with
// isDir set: a name that starts with its year (2018 Movie Title) is also a
// match. Otherwise it behaves like Parse.
func ParseFolder(title string) (Release, error) {
	return parse(title, mode{folder: true})
}

// mode adjusts the cascade for names read from a file path.
type mode struct {
	// folder accepts a name that starts with its year (2018 Movie Title)
	// as a match, as Radarr's ParseMovieTitle with isDir set adds its
	// year-first rule.
	folder bool
	// followed reads the name as the start of a longer name, so a trailing
	// repost tag (-NZBGeek) is not at the end and stays the group, as
	// Radarr strips repost tags only at the end of the whole name.
	followed bool
}

// parse runs the cascade in the given mode.
func parse(title string, mode mode) (Release, error) {
	if len(title) > MaxTitleBytes || !utf8.ValidString(title) {
		return Release{}, ErrInvalidTitle
	}

	m := matcher{mode: mode}
	input := []rune(releaseSeparators.Replace(strings.TrimSpace(title)))
	if match := m.find(extension, input); match != nil {
		input = input[:match.Index]
	}
	if match := m.find(websitePrefix, input); match != nil {
		input = input[match.Length:]
	}

	out := Release{Attributes: Attributes{Modifier: "none", Revision: Revision{Version: 1}}}
	attrs := &out.Attributes
	if m.find(rejectHashed, input) != nil {
		attrs.Obfuscated, out.Rejected = true, true
		return out, m.err
	}
	lower := strings.ToLower(title)
	out.Rejected = strings.Contains(lower, "password") && strings.Contains(lower, "yenc") ||
		!strings.ContainsFunc(title, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })

	if leading := m.find(leadingGroup, input); leading != nil {
		attrs.Group = capture(leading, "group")
		input = input[leading.Length:]
		attrs.Extra = m.find(extraTag, []rune(attrs.Group)) != nil
	}
	if hash := m.find(hashTag, input); hash != nil {
		attrs.Hash = strings.ToUpper(capture(hash, "hash"))
	}
	if m.find(rejectHashed, input) != nil {
		attrs.Obfuscated, out.Rejected = true, true
		return out, m.err
	}

	// Separate the candidate title span from the technical suffix before
	// looking for a year, so a year in the group cannot identify the movie.
	name := input
	if boundary := m.find(qualityBoundary, input); boundary != nil && boundary.Index > 0 {
		name = input[:boundary.Index]
	}
	rawTitle, suffix, matched := m.structure(input, name, &out)
	// Radarr reads the revision from the whole name. A year anchors the movie
	// title, so a title word such as Proper is not read as a PROPER tag then:
	// the revision is read from the year onward (an anime "2018v2" needs the
	// year's last digit). Without a year the title span is uncertain and the
	// whole name is used.
	revisionInput := title
	if out.Year != 0 {
		start := len(input) - len(suffix)
		if at := lastIndex(input[:start], []rune(strconv.Itoa(out.Year))); at >= 0 {
			start = at
		}
		revisionInput = string(input[start:])
	}
	// Some source tags immediately precede the yearless movie boundary.
	// Include them in quality detection while retaining the title span.
	var qualityPrefixInput []rune
	if out.Year == 0 && len(suffix) < len(input) {
		start := len(input) - len(suffix)
		if prefix := m.find(qualityPrefix, input[:start]); prefix != nil {
			qualityPrefixInput = input[prefix.Index:start]
		}
	}
	out.Title, out.AlternateTitles = m.titles(rawTitle)
	out.Rejected = out.Rejected || !matched || out.Title == ""
	attrs.Episodic = m.find(episodeTag, input) != nil || m.find(dailyTag, name) != nil
	attrs.Extra = attrs.Extra || m.find(extraTag, suffix) != nil
	attrs.Obfuscated = m.find(rejectObfuscated, suffix) != nil
	if attrs.Group == "" {
		attrs.Group, suffix = m.releaseGroup(suffix, out.Year != 0)
	}
	out.IMDbID = strings.ToLower(capture(m.find(imdbID, suffix), "id"))
	out.TMDbID = number(capture(m.find(tmdbID, suffix), "id"))
	for _, match := range m.all(edition, suffix) {
		value := cleanTitle(match.String())
		if !slices.Contains(out.Editions, value) {
			out.Editions = append(out.Editions, value)
		}
	}
	if len(qualityPrefixInput) != 0 {
		suffix = append(slices.Clone(qualityPrefixInput), suffix...)
	}
	m.attributes(title, suffix, attrs)
	attrs.Revision = m.revisionOf(revisionInput)
	if m.err != nil {
		return Release{}, m.err
	}
	return out, nil
}

// structure reports whether one of the Radarr title rules matched. The
// year-first and attribute-only fallbacks are Bonnyread's own: Radarr's
// ParseMovieTitle rejects such names outside folder mode. In folder mode the
// year-first fallback stands in for Radarr's folder rule.
func (m *matcher) structure(input, name []rune, out *Release) ([]rune, []rune, bool) {
	attrs := &out.Attributes
	rules := movieStructure
	switch {
	case attrs.Group != "" && attrs.Hash != "":
		rules = hashedAnimeStructure
	case attrs.Group != "":
		rules = animeStructure
	}

	for _, rule := range rules {
		target := name
		if rule == animeInfo {
			hash := m.find(hashTag, input)
			if hash == nil {
				continue
			}
			target = input[:hash.Index]
		}
		match := m.find(rule, target)
		if match == nil {
			continue
		}
		if rule == trackerMarker && match.Index > 0 {
			return input[:match.Index], input[match.Index+match.Length:], true
		}
		title := match.GroupByName("title")
		if title == nil || title.Length == 0 {
			continue
		}
		suffix := input[match.Index+match.Length:]
		if rule == trackerLanguage {
			// Keep the language/edition in the suffix and find a year after
			// the language tag if the tracker supplied one.
			tagEnd := match.Index + match.Length
			if tagEnd < len(input) {
				out.Year = number(capture(m.findFrom(trackerYear, input, tagEnd+1), "year"))
			}
			if out.Year == 0 && m.find(plainYear, title.Runes()) != nil {
				continue
			}
			return title.Runes(), input[title.Index+title.Length:], true
		}
		out.Year = number(capture(match, "year"))
		out.SecondaryYear = number(capture(m.find(secondaryYear, suffix), "year"))
		if value := capture(match, "edition"); value != "" {
			out.Editions = []string{cleanTitle(value)}
		}
		if rule == animeVersion || rule == animeInfo {
			suffix = input[title.Index+title.Length:]
		}
		return title.Runes(), suffix, true
	}
	if match := m.find(yearFirst, name); match != nil {
		out.Year = number(capture(match, "year"))
		return match.GroupByName("title").Runes(), input[len(name):], m.folder
	}
	if len(name) < len(input) {
		// Only before a trailing dash group, so a year inside the release
		// group cannot identify the movie.
		end := len(input)
		for index := len(input) - 1; index >= len(name); index-- {
			if input[index] == '-' {
				end = index
				break
			}
		}
		// A late year is what Radarr's year rules match after the technical
		// tags, so only a yearless name stays unmatched.
		out.Year = number(capture(m.findFrom(lateYear, input[:end], len(name)), "year"))
		return name, input[len(name):], out.Year != 0
	}
	// Attribute-only indexer entries still carry useful observations.
	return name, input, false
}

func (m *matcher) titles(title []rune) (string, []string) {
	var titles []string
	start := 0
	for _, separator := range m.all(alternateTitle, title) {
		value := titleText(string(title[start:separator.Index]))
		if value != "" && !slices.Contains(titles, value) {
			titles = append(titles, value)
		}
		start = separator.Index + separator.Length
	}
	value := titleText(string(title[start:]))
	if start != 0 {
		value = strings.TrimSuffix(value, ")")
	}
	if value != "" && !slices.Contains(titles, value) {
		titles = append(titles, value)
	}
	if len(titles) == 0 {
		return "", nil
	}
	return titles[0], titles[1:]
}

// titleText joins dot-separated words with spaces like cleanTitle, but keeps
// the dots of acronyms (U.N.C.L.E., L.A.) and "Dr." as Radarr's
// ParseMovieMatchCollection does.
func titleText(title string) string {
	parts := strings.Split(strings.Trim(title, " ._-"), ".")
	var out strings.Builder
	acronym := false
	for n, part := range parts {
		next := ""
		if n+1 < len(parts) {
			next = parts[n+1]
		}
		lower := strings.ToLower(part)
		single := utf8.RuneCountInString(part) == 1
		switch {
		case single && lower != "a" && !isInteger(part) && (acronym || n < len(parts)-1) &&
			(acronym || utf8.RuneCountInString(next) != 1 || !isInteger(next)),
			lower == "a" && (acronym || utf8.RuneCountInString(next) == 1),
			lower == "dr":
			out.WriteString(part + ".")
			acronym = true
		default:
			if acronym {
				out.WriteString(" ")
				acronym = false
			}
			out.WriteString(part + " ")
		}
	}
	return strings.Join(strings.Fields(out.String()), " ")
}

func isInteger(value string) bool {
	_, err := strconv.Atoi(strings.TrimSpace(value))
	return err == nil
}

func cleanTitle(title string) string {
	return strings.Join(strings.Fields(titleSeparators.Replace(strings.Trim(title, " ._-"))), " ")
}

func number(value string) int {
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return n
}

// lastIndex returns the start of the last occurrence of needle in haystack, or -1.
func lastIndex(haystack, needle []rune) int {
	for at := len(haystack) - len(needle); at >= 0; at-- {
		if slices.Equal(haystack[at:at+len(needle)], needle) {
			return at
		}
	}
	return -1
}
