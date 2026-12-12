package main

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/moistari/rls"
)

type fields map[string]any

type structure struct {
	title                   string
	year, season, dailyPart int
	episodes, absolute      []int
	date                    string
	pack, found             bool
}

func (s structure) fields() fields {
	return fields{
		"title": s.title, "year": s.year, "season": s.season, "episodes": s.episodes,
		"absolute": s.absolute, "date": s.date, "pack": s.pack, "daily_part": s.dailyPart,
		"rejected": !s.found,
	}
}

func number(s string) int {
	i, _ := strconv.Atoi(s)
	return i
}

func tag(s string) string {
	return strings.ToLower(tagSeparators.Replace(s))
}

func cleanTitle(s string) string {
	return strings.Join(strings.Fields(titleSeparators.Replace(strings.Trim(s, " ._-(["))), " ")
}

type numberRule struct {
	kind    string
	pattern *regexp2.Regexp
}

func timedPattern(expr string) *regexp2.Regexp {
	p := regexp2.MustCompile(expr, regexp2.IgnoreCase)
	p.MatchTimeout = 50 * time.Millisecond
	return p
}

// Original, limited ordered rules for the experiment. Both Go prototypes use
// these for numbering. The hybrid uses rls for the title and attributes.
var numberingRules = []numberRule{
	{"episode", timedPattern(`(?<![\p{L}\p{N}])s(?<season>\d{1,3})[._ ]*e(?<episode>\d{1,4})(?!\d)(?:(?<range>[._ ]*-[._ ]*e?\d{1,4}(?!\d|[pi]\b))|(?<more>(?:[._ ]*e\d{1,4})+))?`)},
	{"episode", timedPattern(`(?<![\p{L}\p{N}])(?<season>\d{1,4})x(?<episode>\d{1,4})(?!\d|[pi]\b)`)},
	{"daily", timedPattern(`(?<!\d)(?<year>19\d\d|20\d\d)(?<sep>[. -])(?<month>\d{2})\k<sep>(?<day>\d{2})(?!\d)`)},
	{"season", timedPattern(`(?<![\p{L}\p{N}])(?:s|season[ ._-]+)(?<season>\d{1,3})(?![\p{L}\p{N}])`)},
	{"absolute", timedPattern(`[ ._]+-[ ._]+(?<episode>\d{1,4})(?:v\d+)?(?=[ ._\[(-]|$)`)},
	{"movie", timedPattern(`(?<![\p{L}\p{N}])(?<year>19\d\d|20\d\d)(?![\p{L}\p{N}])`)},
}

var (
	tagSeparators   = strings.NewReplacer("-", "", ".", "", "_", "", " ", "")
	titleSeparators = strings.NewReplacer(".", " ", "_", " ")
	bracketPrefix   = regexp.MustCompile(`^\s*\[([^]]+)\][ ._-]*`)
	releaseSuffix   = regexp.MustCompile(`(?i)\.(mkv|mp4|avi|ts|m2ts|srt|nzb|torrent)$`)
	digits          = regexp.MustCompile(`\d+`)
	resolution      = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(480|576|720|1080|2160|4320)[pi](?:$|[^a-z0-9])`)
	groupSuffix     = regexp.MustCompile(`-([\p{L}\p{N}][\p{L}\p{N}_]*)(?:\s*)$`)
	sourceTag       = regexp.MustCompile(`(?i)\b(webrip|web[ ._-]?dl|web|blu[ ._-]?ray|bd[ ._-]?rip|dvd(?:[ ._-]?rip)?|[hpds]dtv|cam|telesync)\b`)
	modifierTag     = regexp.MustCompile(`(?i)\b(remux|raw[ ._-]?hd|brdisk)\b`)
	revisionTag     = regexp.MustCompile(`(?i)\b(proper|repack|rerip|v[2-9])\b`)
	codecTag        = regexp.MustCompile(`(?i)\b(x26[45]|h[ ._-]?26[45]|hevc|avc|av1|xvid)\b`)
	hdrTag          = regexp.MustCompile(`(?i)\b(?:dolby[ ._-]?vision|dv|hdr10\+|hdr10\b|hdr\b|hlg\b)`)
	languageTag     = regexp.MustCompile(`(?i)\b(english|eng|french|fre|german|ger|spanish|spa|italian|ita|japanese|jpn|russian|rus)\b`)
)

func prototypeStructure(title, app string) structure {
	input := bracketPrefix.ReplaceAllString(releaseSuffix.ReplaceAllString(title, ""), "")
	for _, rule := range numberingRules {
		if (app == "sonarr") == (rule.kind == "movie") {
			continue
		}
		m, err := rule.pattern.FindStringMatch(input)
		if err != nil {
			panic(err)
		}
		if m == nil {
			continue
		}
		part := func(name string) string {
			if group := m.GroupByName(name); group != nil {
				return group.String()
			}
			return ""
		}
		s := structure{
			title: cleanTitle(string([]rune(input)[:m.Index])),
			year:  number(part("year")), season: number(part("season")), found: true,
		}
		switch rule.kind {
		case "movie":
			s.found = s.title != ""
		case "episode":
			first := number(part("episode"))
			s.episodes = []int{first}
			if last := digits.FindString(part("range")); last != "" && number(last)-first <= 100 {
				for i := first + 1; i <= number(last); i++ {
					s.episodes = append(s.episodes, i)
				}
			}
			for _, next := range digits.FindAllString(part("more"), -1) {
				s.episodes = append(s.episodes, number(next))
			}
		case "daily":
			date := part("year") + "-" + part("month") + "-" + part("day")
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				continue
			}
			s.date = date
		case "season":
			s.pack = true
		case "absolute":
			s.absolute = []int{number(part("episode"))}
		}
		return s
	}
	return structure{}
}

func canonicalSource(s string) string {
	switch t := tag(s); t {
	case "web", "webdl":
		return "webdl"
	case "bluray", "blurayrip", "bdrip", "brdrip":
		return "bluray"
	case "hdtv", "pdtv", "sdtv", "dstv", "hdtvrip":
		return "tv"
	case "dvdrip", "dvd", "dvdr":
		return "dvd"
	default:
		return t
	}
}

func canonicalCodec(s string) string {
	switch t := tag(s); t {
	case "x264", "h264", "avc":
		return "avc"
	case "x265", "h265", "hevc":
		return "hevc"
	default:
		return t
	}
}

func canonicalHDR(s string) string {
	switch t := tag(s); t {
	case "dv", "dolbyvision", "dolbyvisionhdr":
		return "dv"
	default:
		return t
	}
}

func canonicalLanguage(s string) string {
	switch t := tag(s); t {
	case "eng":
		return "english"
	case "fre", "fra":
		return "french"
	case "ger", "deu":
		return "german"
	case "spa":
		return "spanish"
	case "ita":
		return "italian"
	case "jpn":
		return "japanese"
	case "rus":
		return "russian"
	case "brazilian", "portuguesebr", "portuguesebrazil":
		return "portuguesebrazil"
	default:
		return t
	}
}

func canonicalList(input []string, canonical func(string) string) []string {
	var result []string
	for _, item := range input {
		value := canonical(item)
		if !contains(result, value) {
			result = append(result, value)
		}
	}
	return result
}

func revision(tags []string) (version int, repack bool) {
	version = 1
	for _, item := range tags {
		switch t := tag(item); t {
		case "proper":
			version = max(version, 2)
		case "repack", "rerip":
			version = max(version, 2)
			repack = true
		default:
			if strings.HasPrefix(t, "v") {
				version = max(version, number(t[1:]))
			}
		}
	}
	return version, repack
}

func cascadeSample(title, app string) fields {
	result := prototypeStructure(title, app).fields()
	source := canonicalSource(sourceTag.FindString(title))
	res := ""
	if match := resolution.FindStringSubmatch(title); match != nil {
		res = match[1] + "p"
	}
	if res == "" && (source == "dvd" || source == "tv" || source == "webdl" || source == "webrip") {
		res = "480p"
	}
	if res == "" && source == "bluray" {
		res = "720p"
	}
	result["source"], result["resolution"], result["modifier"] = source, res, tag(modifierTag.FindString(title))
	result["version"], result["repack"] = revision(revisionTag.FindAllString(title, -1))
	result["codec"] = canonicalList(codecTag.FindAllString(title, -1), canonicalCodec)
	result["hdr"] = canonicalList(hdrTag.FindAllString(title, -1), canonicalHDR)
	result["language"] = canonicalList(languageTag.FindAllString(title, -1), canonicalLanguage)
	result["group"] = ""
	if m := groupSuffix.FindStringSubmatch(releaseSuffix.ReplaceAllString(title, "")); m != nil {
		result["group"] = m[1]
	}
	if m := bracketPrefix.FindStringSubmatch(title); m != nil {
		result["group"] = m[1]
	}
	result["edition"] = ""
	return result
}

func rlsSample(title, app string, hybrid bool) fields {
	parsed := rls.ParseString(title)
	s := structure{year: parsed.Year, season: parsed.Series, found: parsed.Title != ""}
	if parsed.Episode != 0 {
		if parsed.Series != 0 {
			s.episodes = []int{parsed.Episode}
		} else {
			s.absolute = []int{parsed.Episode}
		}
	}
	if parsed.Month != 0 && parsed.Day != 0 {
		s.date = time.Date(parsed.Year, time.Month(parsed.Month), parsed.Day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)
	}
	s.pack = parsed.Type == rls.Series
	if hybrid {
		s = prototypeStructure(title, app)
	}
	s.title = parsed.Title
	result := s.fields()
	result["source"] = canonicalSource(parsed.Source)
	result["resolution"] = strings.ReplaceAll(tag(parsed.Resolution), "1080i", "1080p")
	result["modifier"] = ""
	for _, other := range parsed.Other {
		switch t := tag(other); t {
		case "remux", "rawhd", "brdisk":
			result["modifier"] = t
		}
	}
	result["codec"] = canonicalList(parsed.Codec, canonicalCodec)
	result["hdr"] = canonicalList(parsed.HDR, canonicalHDR)
	result["language"] = canonicalList(parsed.Language, canonicalLanguage)
	result["group"] = parsed.Group
	result["hash"] = strings.ToUpper(parsed.Sum)
	result["version"], result["repack"] = revision(append([]string{parsed.Version}, parsed.Other...))
	result["edition"] = cleanTitle(strings.Join(append(append([]string{}, parsed.Edition...), parsed.Cut...), " "))
	return result
}
