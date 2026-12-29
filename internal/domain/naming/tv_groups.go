package naming

import (
	"slices"
	"strings"
)

// RangeStyle controls the expansion of episode-number groups. The zero value
// selects PrefixedRange, the default in IMP-063.
type RangeStyle string

const (
	RangeExtend    RangeStyle = "extend"
	RangeDuplicate RangeStyle = "duplicate"
	RangeRepeat    RangeStyle = "repeat"
	RangeScene     RangeStyle = "scene"
	RangeEndpoints RangeStyle = "range"
	RangePrefixed  RangeStyle = "prefixed_range"
)

func plainNumberToken(seg segment, name string) bool {
	return seg.kind == segToken && strings.EqualFold(seg.name, name) &&
		seg.prefix == "" && seg.suffix == "" && seg.wrapper == "" &&
		len(seg.args) <= maxPadWidth && strings.Trim(seg.args, "0") == ""
}

func requiresAbsolute(template string) bool {
	return slices.ContainsFunc(parse(template), func(seg segment) bool {
		return plainNumberToken(seg, "absolute")
	})
}

func episodeMarker(segments []segment, i int) string {
	if i+2 < len(segments) && segments[i+1].kind == segLiteral &&
		plainNumberToken(segments[i], "season") && plainNumberToken(segments[i+2], "episode") {
		marker := segments[i+1].text
		if len(marker) == 1 || len(marker) == 2 && isSeparator(marker[0]) {
			if strings.ContainsRune("eExX", rune(marker[len(marker)-1])) {
				return marker
			}
		}
	}
	return ""
}

// groupSeparator reads the raw component boundaries of the group. A run
// directly before the next token takes precedence over a run after the last one.
func groupSeparator(template string, start, end int) (sep string, follows bool) {
	after := end
	for after < len(template) && isSeparator(template[after]) {
		after++
	}
	if after > end && after < len(template) && template[after] == '{' {
		return template[end:after], true
	}
	before := start
	for before > 0 && isSeparator(template[before-1]) {
		before--
	}
	if before > 0 && before < start && template[before-1] == '}' {
		return template[before:start], false
	}
	return "", false
}

func expandTVGroups(template string, segments []segment, tv TV, style RangeStyle) {
	if len(tv.Episodes) == 0 {
		return
	}
	for i := 0; i < len(segments); i++ {
		first := segments[i]
		if plainNumberToken(first, "absolute") {
			sep, follows := groupSeparator(template, first.offset, first.offset+len(first.text))
			value := ""
			if tv.hasAbsoluteNumbers() {
				value = absoluteGroup(tv.Episodes, len(first.args), sep, style)
			} else if sep != "" {
				if follows {
					segments[i+1].text = strings.TrimPrefix(segments[i+1].text, sep)
				} else {
					segments[i-1].text = strings.TrimSuffix(segments[i-1].text, sep)
				}
			}
			segments[i] = segment{kind: segLiteral, text: value}
			continue
		}
		if marker := episodeMarker(segments, i); marker != "" {
			last := segments[i+2]
			start := first.offset
			prefix := ""
			if start > 0 && strings.ContainsRune("sS", rune(template[start-1])) {
				prefix = template[start-1 : start]
				start--
			}
			sep, _ := groupSeparator(template, start, last.offset+len(last.text))
			value := seasonEpisodeGroup(tv.Episodes, len(first.args), len(last.args), prefix, marker, sep, style)
			segments[i] = segment{kind: segLiteral, text: value}
			segments[i+1] = segment{kind: segLiteral}
			segments[i+2] = segment{kind: segLiteral}
			i += 2
		}
	}
}

func seasonEpisodeGroup(episodes []Episode, seasonPad, episodePad int, prefix, marker, sep string, style RangeStyle) string {
	season := number(episodes[0].Season, seasonPad)
	value := season + marker + number(episodes[0].Number, episodePad)
	if len(episodes) == 1 {
		return value
	}
	last := episodes[len(episodes)-1:]
	trailing := episodes[1:]
	var join string
	switch style {
	case RangeExtend:
		join = "-"
	case RangeDuplicate:
		join = sep + prefix + season + marker
	case RangeRepeat:
		join = marker
	case RangeScene:
		join = "-" + marker
	case RangeEndpoints:
		join, trailing = "-", last
	default:
		join, trailing = "-"+marker, last
	}
	var result strings.Builder
	result.WriteString(value)
	for _, episode := range trailing {
		result.WriteString(join)
		result.WriteString(number(episode.Number, episodePad))
	}
	return result.String()
}

func absoluteGroup(episodes []Episode, pad int, sep string, style RangeStyle) string {
	if strings.TrimSpace(sep) == "" {
		sep = "-"
	}
	join := "-"
	switch style {
	case RangeDuplicate:
		join = sep
	case RangeRepeat:
		join = strings.TrimSpace(sep)
	case RangeExtend, RangeScene:
	default:
		if len(episodes) > 1 {
			episodes = []Episode{episodes[0], episodes[len(episodes)-1]}
		}
	}
	var result strings.Builder
	for i, episode := range episodes {
		if i > 0 {
			result.WriteString(join)
		}
		result.WriteString(number(*episode.Absolute, pad))
	}
	return result.String()
}
