package main

import (
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

func (m *cascadeMatch) quality(input, suffix string) releaseparser.Axes {
	source, modifier := m.source(suffix)
	pixels := m.resolution(suffix)
	switch {
	case m.find("quality.brdisk", suffix) != nil:
		source, modifier = "bluray", "brdisk"
	case m.find("quality.rawhd", suffix) != nil:
		source, modifier = "hdtv", "rawhd"
	case m.find("quality.remux", suffix) != nil:
		source, modifier = "bluray", "remux"
	}
	switch source {
	case "bluray":
		if pixels == 0 {
			pixels = 720
		}
	case "webdl", "webrip", "dvd", "hdtv":
		if pixels == 0 {
			pixels = 480
		}
	case "":
		if pixels > 0 {
			source = "hdtv"
		}
	}

	codec := ""
	match := m.find("quality.codec", suffix)
	if h264 := m.find("acquisition.h264", suffix); h264 != nil && (match == nil || h264.Index < match.Index) {
		codec = "h264"
	} else if match != nil {
		codec = token(strings.ReplaceAll(match.String(), "_", ""))
		switch codec {
		case "h264", "x264", "avc":
			codec = "h264"
		case "h265", "x265", "hevc":
			codec = "h265"
		}
	}
	var hdr []string
	for _, match := range m.all("quality.hdr", suffix) {
		tag := token(strings.ReplaceAll(match.String(), "_", ""))
		switch tag {
		case "dv", "dovi", "dolbyvision":
			tag = "dolby_vision"
		case "hdr10+", "hdr10plus":
			tag = "hdr10plus"
		case "hdr":
			tag = "hdr10"
		}
		if !slices.Contains(hdr, tag) {
			hdr = append(hdr, tag)
		}
	}
	return releaseparser.Axes{
		"source":     observation(textOrNil(source)),
		"resolution": nullableNumber(pixels),
		"modifier":   observation(modifier),
		"codec":      observation(textOrNil(codec)),
		"hdr":        observation(hdr),
		"revision":   observation(m.revision(input)),
	}
}

func (m *cascadeMatch) source(title string) (string, string) {
	match := m.find("quality.source", title)
	if web := m.find("acquisition.webdl", title); web != nil && (match == nil || web.Index < match.Index) {
		return "webdl", "none"
	}
	if match != nil {
		for _, source := range []string{"bluray", "webdl", "webrip", "hdtv", "bdrip", "dvd", "screener", "telesync", "telecine", "cam", "workprint", "regional"} {
			if capture(match, source) == "" {
				continue
			}
			switch source {
			case "bdrip":
				return "bluray", "none"
			case "screener", "regional":
				return "dvd", source
			default:
				return source, "none"
			}
		}
	}
	switch {
	case m.find("quality.anime_web", title) != nil:
		return "webdl", "none"
	case m.find("quality.anime_bluray", title) != nil:
		return "bluray", "none"
	}
	return "", "none"
}

func (m *cascadeMatch) resolution(title string) int {
	if match := m.find("acquisition.resolutions", title); match != nil {
		return atoi(capture(match, "resolution"))
	}
	if match := m.find("quality.resolution", title); match != nil {
		for _, name := range []string{"r360", "r480", "r540", "r576", "r720", "r1080", "r2160", "r4320"} {
			if capture(match, name) != "" {
				return atoi(name[1:])
			}
		}
	}
	if m.find("quality.uhd", title) != nil {
		return 2160
	}
	return 0
}

func (m *cascadeMatch) revision(input string) releaseRevision {
	revision := releaseRevision{Version: 1}
	if version := capture(m.find("quality.version", input), "version"); version != "" {
		revision.Version = max(1, atoi(version))
	}
	revision.IsRepack = m.find("quality.repack", input) != nil
	if revision.IsRepack || m.find("quality.proper", input) != nil {
		revision.Version++
	}
	revision.Real = len(m.all("quality.real", input))
	return revision
}

var shortLanguages = map[string]string{
	"eng": "en", "ing": "en", "truefrench": "fr", "fr": "fr", "vf": "fr", "vf2": "fr", "vfq": "fr", "vff": "fr", "vfi": "fr", "fre": "fr", "fra": "fr",
	"swissgerman": "de", "videomann": "de", "ger": "de", "español": "es", "castellano": "es", "esp": "es", "spa": "es",
	"ita": "it", "jpn": "ja", "jap": "ja", "rus": "ru", "ru": "ru", "mandarin": "zh", "cantonese": "zh",
	"por": "pt", "hun": "hu", "ukr": "uk", "tur": "tr", "hebdub": "he", "bgaudio": "bg",
	"LT": "lt", "CZ": "cs", "PL": "pl", "BG": "bg", "SK": "sk", "DE": "de",
}

func (m *cascadeMatch) languages(title string) []string {
	var languages []string
	for _, rule := range []string{"language.name_or_tag", "language.uppercase_tag"} {
		for _, match := range m.all(rule, title) {
			name := match.String()
			code := shortLanguages[name]
			if code == "" {
				name = strings.ToLower(name)
				code = shortLanguages[name]
			}
			if code == "" {
				code = isoCodes[name]
			}
			if code != "" && !slices.Contains(languages, code) {
				languages = append(languages, code)
			}
		}
	}
	if len(languages) == 0 {
		return []string{"Unknown"}
	}
	if len(languages) == 1 && languages[0] == "de" && m.find("language.german_multi", title) != nil {
		languages = append(languages, "en")
	}
	return languages
}

func (m *cascadeMatch) group(title string) string {
	if anime := capture(m.find("group.anime", title), "group"); anime != "" {
		return anime
	}
	if repost := m.find("group.repost", title); repost != nil {
		title = before(title, repost.Index)
	}
	for _, id := range []string{"group.exceptions_exact", "group.exceptions_bracket", "group.dash_or_bracket"} {
		matches := m.all(id, title)
		if len(matches) == 0 {
			continue
		}
		group := capture(matches[len(matches)-1], "group")
		if m.find("group.invalid", group) == nil {
			return group
		}
		break
	}
	return ""
}
