// SPDX-License-Identifier: GPL-3.0-or-later
//
// Adapted from Sonarr's QualityParser, Quality, QualityFinder,
// MediaFileExtensions and ReleaseGroupParser. See NOTICE.arr.md.

package tv

import (
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

type Quality = releaseparser.TVQuality
type Attributes = releaseparser.TVAttributes
type Revision = releaseparser.Revision

// Sonarr quality sources, in QualitySource order.
const (
	sourceUnknown = iota
	sourceTelevision
	sourceTelevisionRaw
	sourceWeb
	sourceWebRip
	sourceDVD
	sourceBluray
	sourceBlurayRaw
)

type quality struct{ source, resolution int }

var (
	qUnknown      = quality{sourceUnknown, 0}
	qSDTV         = quality{sourceTelevision, 480}
	qDVD          = quality{sourceDVD, 480}
	qWEBRip480    = quality{sourceWebRip, 480}
	qWEBDL480     = quality{sourceWeb, 480}
	qBluray480    = quality{sourceBluray, 480}
	qBluray576    = quality{sourceBluray, 576}
	qHDTV720      = quality{sourceTelevision, 720}
	qWEBRip720    = quality{sourceWebRip, 720}
	qWEBDL720     = quality{sourceWeb, 720}
	qBluray720    = quality{sourceBluray, 720}
	qBluray1080   = quality{sourceBluray, 1080}
	qHDTV1080     = quality{sourceTelevision, 1080}
	qWEBRip1080   = quality{sourceWebRip, 1080}
	qWEBDL1080    = quality{sourceWeb, 1080}
	qRawHD        = quality{sourceTelevisionRaw, 1080}
	qHDTV2160     = quality{sourceTelevision, 2160}
	qWEBRip2160   = quality{sourceWebRip, 2160}
	qWEBDL2160    = quality{sourceWeb, 2160}
	qBluray2160   = quality{sourceBluray, 2160}
	qRemux1080    = quality{sourceBlurayRaw, 1080}
	qRemux2160    = quality{sourceBlurayRaw, 2160}
	allQualities  = []quality{qUnknown, qSDTV, qDVD, qWEBRip480, qWEBDL480, qBluray480, qBluray576, qHDTV720, qWEBRip720, qWEBDL720, qBluray720, qBluray1080, qHDTV1080, qWEBRip1080, qWEBDL1080, qRawHD, qHDTV2160, qWEBRip2160, qWEBDL2160, qBluray2160, qRemux1080, qRemux2160}
	extensionSDTV = ".m4v .3gp .nsv .ty .strm .rm .rmvb .m3u .ifo .mov .qt .divx .xvid .bivx .nrg .pva .wmv .asf .asx .ogm .ogv .m2v .avi .bin .dat .dvr-ms .mpg .mpeg .mp4 .avc .vp3 .svq3 .nuv .viv .dv .fli .flv .wpl"
)

func extensionQuality(extension string) quality {
	extension = strings.ToLower(extension)
	switch extension {
	case ".img", ".iso", ".vob":
		return qDVD
	case ".mkv", ".ts", ".wtv":
		return qHDTV720
	case ".m2ts":
		return qBluray720
	case "":
		return qUnknown
	}
	for _, sdtv := range strings.Fields(extensionSDTV) {
		if extension == sdtv {
			return qSDTV
		}
	}
	return qUnknown
}

func findBySourceAndResolution(source, resolution int) quality {
	for _, q := range allQualities {
		if q.source == source && q.resolution == resolution {
			return q
		}
	}
	if resolution < 720 {
		switch source {
		case sourceTelevision:
			return qSDTV
		case sourceWeb:
			return qWEBDL480
		case sourceWebRip:
			return qWEBRip480
		}
	}
	nearest := qUnknown
	best := -1
	for _, q := range allQualities {
		if q.resolution == resolution && q.source >= source && (best < 0 || q.source < best) {
			nearest, best = q, q.source
		}
	}
	return nearest
}

func (q quality) project() Quality {
	out := Quality{Resolution: q.resolution}
	switch q.source {
	case sourceTelevision:
		out.Source, out.Modifier = "hdtv", "none"
	case sourceTelevisionRaw:
		out.Source, out.Modifier = "hdtv", "rawhd"
	case sourceWeb:
		out.Source, out.Modifier = "webdl", "none"
	case sourceWebRip:
		out.Source, out.Modifier = "webrip", "none"
	case sourceDVD:
		out.Source, out.Modifier = "dvd", "none"
	case sourceBluray:
		out.Source, out.Modifier = "bluray", "none"
	case sourceBlurayRaw:
		out.Source, out.Modifier = "bluray", "remux"
	}
	return out
}

var (
	qualitySource = compile(`\b(?:
		(?<bluray>BluRay|Blu-Ray|HD-?DVD|BDMux|BD(?!$))|
		(?<webdl>WEB[-_. ]DL(?:mux)?|WEBDL|AmazonHD|AmazonSD|iTunesHD|MaxdomeHD|NetflixU?HD|WebHD|HBOMaxHD|DisneyHD|[. ]WEB[. ](?:[xh][ .]?26[456]|AVC|HEVC|EAC3|DDP?[ .]?5[. ]1)|[. ](?-i:WEB)$|(?:720|1080|2160)p[-. ]WEB[-. ]|[-. ]WEB[-. ](?:720|1080|2160)p|\b\s\/\sWEB\s\/\s\b|(?:AMZN|ATVP|DP|NF)[. -]WEB[. -](?!Rip))|
		(?<webrip>WebRip|Web-Rip|WEBMux)|
		(?<hdtv>HDTV)|
		(?<bdrip>BDRip|BDLight)|
		(?<brrip>BRRip)|
		(?<dvd>DVD|DVDRip|NTSC|PAL|xvidvd)|
		(?<dsr>WS[-_. ]DSR|DSR)|
		(?<pdtv>PDTV)|
		(?<sdtv>SDTV)|
		(?<tvrip>TVRip)
		)(?:\b|$|[ .])`, regexp2.IgnoreCase|regexp2.IgnorePatternWhitespace)
	rawHD               = ignoreCase(`\b(?<rawhd>RawHD|Raw[-_. ]HD)\b`)
	mpeg2               = caseSensitive(`\b(?<mpeg2>MPEG[-_. ]?2)\b`)
	properTag           = ignoreCase(`\b(?<proper>proper)\b`)
	repackTag           = ignoreCase(`\b(?<repack>repack\d?|rerip\d?)\b`)
	versionTag          = ignoreCase(`\d[-._ ]?v(?<version>\d)[-._ ]|\[v(?<version>\d)\]|repack(?<version>\d)|rerip(?<version>\d)|(?:480|576|720|1080|2160)p[._ ]v(?<version>\d)`)
	realTag             = caseSensitive(`\b(?<real>REAL)\b`)
	resolutionTag       = ignoreCase(`\b(?:(?<R360p>360p)|(?<R480p>480p|480i|640x480|848x480)|(?<R540p>540p)|(?<R576p>576p)|(?<R720p>720p|1280x720|960p)|(?<R1080p>1080p|1920x1080|1440p|FHD|1080i|4kto1080p)|(?<R2160p>2160p|3840x2160|4k[-_. ](?:UHD|HEVC|BD|H26[56])|(?:UHD|HEVC|BD|H26[56])[-_. ]4k))\b`)
	alternateResolution = ignoreCase(`\b(?<R2160p>UHD)\b|(?<R2160p>\[4K\])`)
	codecTag            = ignoreCase(`\b(?:(?<x264>x264)|(?<h264>h264)|(?<xvidhd>XvidHD)|(?<xvid>Xvid)|(?<divx>divx))\b`)
	otherSource         = ignoreCase(`(?<hdtv>HD[-_. ]TV)|(?<sdtv>SD[-_. ]TV)`)
	animeBluray         = ignoreCase(`bd(?:720|1080|2160)|(?<=[-_. (\[])bd(?=[-_. )\]])`)
	animeWebDL          = ignoreCase(`\[WEB\]|[\[\(]WEB[ .]`)
	highDefPDTV         = ignoreCase(`hr[-_. ]ws`)
	remuxTag            = ignoreCase(`(?:[_. ]|\d{4}p-|\bHybrid-)(?<remux>(?:(BD|UHD)[-_. ]?)?Remux)\b|(?<remux>(?:(BD|UHD)[-_. ]?)?Remux[_. ]\d{4}p)`)

	releaseGroupTag      = ignoreCase(`-(?<releasegroup>[A-Za-zÀ-ÖØ-öø-ÿ0-9]+(?<part2>-[A-Za-zÀ-ÖØ-öø-ÿ0-9]+)?(?!.+?(?:HDTV|SDTV|480p|576p|720p|1080p|2160p)))(?<!(?:HDTV|SDTV|WEB-DL|Blu-Ray|480p|576p|720p|1080p|2160p|DTS-HD|DTS-X|DTS-MA|DTS-ES|-ES|-EN|-CAT|-GER|-FRA|-FRE|-ITA|\d{1,2}-bit|[ ._]\d{4}-\d{2}|-\d{2})(?:\k<part2>)?)(?:\b|[-._ ]|$)|[-._ ]\[(?<releasegroup>[A-Za-zÀ-ÖØ-öø-ÿ0-9]+)\]$`)
	invalidReleaseGroup  = ignoreCase(`^([se]\d+|[0-9a-f]{8})$`)
	animeReleaseGroup    = ignoreCase(`^(?:\[(?<subgroup>(?!\s).+?(?<!\s))\](?:_|-|\s|\.)?)`)
	exactExceptionGroup  = ignoreCase(`(?:(?<releasegroup>Fight-BB|VARYG|E\.N\.D|KRaLiMaRKo|BluDragon|DarQ|KCRT|BEN[_. ]THE[_. ]MEN|TAoE|QxR|Vialle)\b)`)
	closingExceptionGrp  = ignoreCase(`(?<=[._ \[])(?<releasegroup>(Joy|ImE|UTR|t3nzin|Anime Time|Project Angel|Hakata Ramen|HONE|Vyndros|SEV|Garshasp|Kappa|Natty|RCVR|SAMPA|YOGI|r00t|EDGE2020|Celdra)(?=\]|\)))`)
	cleanReleaseGroupTag = ignoreCase(`^(.*?[-._ ](S\d+E\d+)[-._ ])|(-(RP|1|NZBGeek|\[N-Z-B\]|Obfuscated|Scrambled|sample|Pre|postbot|xpost|Rakuv[a-z0-9]*|WhiteRev|BUYMORE|AsRequested|AlternativeToRequested|GEROV|Z0iDS3N|Chamele0n|4P|4Planet|AlteZachen|RePACKPOST))+$`)
)

// ParseAttributes reads quality, revision and release group as Sonarr's
// QualityParser and ReleaseGroupParser do.
func ParseAttributes(title string) (Attributes, error) {
	if len(title) > maxTitleBytes {
		return Attributes{}, ErrInvalidTitle
	}
	m := &matcher{}
	q, revision, namedSource := m.qualityAttributes(title, true)
	group := m.releaseGroup(title)
	if m.err != nil {
		return Attributes{}, m.err
	}
	return Attributes{Quality: q.project(), Revision: revision, Group: group, NamedSource: namedSource}, nil
}

// ParseCutoffQuality reads the quality evidence that file cutoff checks need.
// Reversed titles still go through the full normalization used by Parse.
func ParseCutoffQuality(title string) (Quality, bool, error) {
	if len(title) > maxTitleBytes || !utf8.ValidString(title) {
		return Quality{}, false, ErrInvalidTitle
	}
	m := &matcher{}
	if m.find(reversedTitle, title) != nil {
		parsed, err := Parse(title)
		if err != nil && !errors.Is(err, ErrNotParsed) {
			return Quality{}, false, err
		}
		if parsed.Name != "" {
			title = parsed.Name
		}
	}
	q, _, named := m.qualityAttributes(title, false)
	return q.project(), named, m.err
}

func (m *matcher) qualityAttributes(title string, withRevision bool) (quality, Revision, bool) {
	name := strings.TrimSpace(title)
	q, revision, named := m.parseQualityName(name, withRevision)
	if q == qUnknown && !strings.ContainsAny(name, "\"<>|\x00") {
		q = extensionQuality(filepath.Ext(name))
	}
	return q, revision, named
}

func (m *matcher) parseQualityName(name string, withRevision bool) (quality, Revision, bool) {
	normalized := strings.TrimSpace(strings.ReplaceAll(name, "_", " "))
	var revision Revision
	if withRevision {
		revision = m.revision(name, normalized)
	}
	if m.find(rawHD, normalized) != nil {
		return qRawHD, revision, true
	}
	sources := m.all(qualitySource, normalized)
	resolution := m.resolution(normalized)
	codec := m.find(codecTag, normalized)
	remux := m.find(remuxTag, normalized) != nil
	lower := strings.ToLower(normalized)
	has := func(token string) bool { return strings.Contains(lower, strings.ToLower(token)) }

	if len(sources) > 0 {
		source := sources[len(sources)-1]
		switch {
		case group(source, "bluray") != nil:
			switch {
			case group(codec, "xvid") != nil || group(codec, "divx") != nil:
				return qBluray480, revision, true
			case resolution == 2160:
				return pick(remux, qRemux2160, qBluray2160), revision, true
			case resolution == 1080:
				return pick(remux, qRemux1080, qBluray1080), revision, true
			case resolution == 576:
				return qBluray576, revision, true
			case resolution == 360 || resolution == 480 || resolution == 540:
				return qBluray480, revision, true
			case remux && resolution != 720:
				return qRemux1080, revision, true
			}
			return qBluray720, revision, true
		case group(source, "webdl") != nil:
			switch {
			case resolution == 2160:
				return qWEBDL2160, revision, true
			case resolution == 1080:
				return qWEBDL1080, revision, true
			case resolution == 720 || strings.Contains(name, "[WEBDL]"):
				return qWEBDL720, revision, true
			}
			return qWEBDL480, revision, true
		case group(source, "webrip") != nil:
			switch resolution {
			case 2160:
				return qWEBRip2160, revision, true
			case 1080:
				return qWEBRip1080, revision, true
			case 720:
				return qWEBRip720, revision, true
			}
			return qWEBRip480, revision, true
		case group(source, "hdtv") != nil:
			switch {
			case m.find(mpeg2, normalized) != nil:
				return qRawHD, revision, true
			case resolution == 2160:
				return qHDTV2160, revision, true
			case resolution == 1080:
				return qHDTV1080, revision, true
			case resolution == 720 || strings.Contains(name, "[HDTV]"):
				return qHDTV720, revision, true
			}
			return qSDTV, revision, true
		case group(source, "bdrip") != nil || group(source, "brrip") != nil:
			switch resolution {
			case 720:
				return qBluray720, revision, true
			case 1080:
				return qBluray1080, revision, true
			case 2160:
				return qBluray2160, revision, true
			}
			return qBluray480, revision, true
		case group(source, "dvd") != nil:
			return qDVD, revision, true
		case group(source, "pdtv") != nil || group(source, "sdtv") != nil || group(source, "dsr") != nil || group(source, "tvrip") != nil:
			switch {
			case resolution == 1080 || has("1080p"):
				return qHDTV1080, revision, true
			case resolution == 720 || has("720p"):
				return qHDTV720, revision, true
			case m.find(highDefPDTV, normalized) != nil:
				return qHDTV720, revision, true
			}
			return qSDTV, revision, true
		}
	}

	if len(sources) == 0 && remux && resolution != 0 {
		switch resolution {
		case 480:
			return qBluray480, revision, true
		case 720:
			return qBluray720, revision, true
		case 2160:
			return qRemux2160, revision, true
		case 1080:
			return qRemux1080, revision, true
		}
	}

	if m.find(animeBluray, normalized) != nil {
		switch {
		case resolution == 360 || resolution == 480 || resolution == 540 || resolution == 576 || has("480p"):
			return qDVD, revision, true
		case resolution == 1080 || has("1080p"):
			return pick(remux, qRemux1080, qBluray1080), revision, true
		case resolution == 2160 || has("2160p"):
			return pick(remux, qRemux2160, qBluray2160), revision, true
		case remux && resolution != 720:
			return qRemux1080, revision, true
		}
		return qBluray720, revision, true
	}

	if m.find(animeWebDL, normalized) != nil {
		switch {
		case resolution == 360 || resolution == 480 || resolution == 540 || resolution == 576 || has("480p"):
			return qWEBDL480, revision, true
		case resolution == 1080 || has("1080p"):
			return qWEBDL1080, revision, true
		case resolution == 2160 || has("2160p"):
			return qWEBDL2160, revision, true
		}
		return qWEBDL720, revision, true
	}

	if resolution != 0 {
		source := sourceUnknown
		if remux {
			source = sourceBlurayRaw
		} else if q := extensionQuality(pathExtension(name)); q != qUnknown {
			source = q.source
		}
		fallback := map[int]quality{2160: qHDTV2160, 1080: qHDTV1080, 720: qHDTV720}
		target := resolution
		if resolution < 720 {
			target = 480
		}
		if source == sourceUnknown {
			if q, ok := fallback[target]; ok {
				return q, revision, false
			}
			return qSDTV, revision, false
		}
		return findBySourceAndResolution(source, target), revision, remux
	}

	if group(codec, "x264") != nil {
		return qSDTV, revision, false
	}
	if strings.Contains(normalized, "848x480") {
		switch {
		case strings.Contains(normalized, "dvd"):
			return qDVD, revision, true
		case has("bluray"):
			return qBluray480, revision, true
		}
		return qSDTV, revision, false
	}
	if has("1280x720") {
		return pick(has("bluray"), qBluray720, qHDTV720), revision, has("bluray")
	}
	if has("1920x1080") {
		return pick(has("bluray"), qBluray1080, qHDTV1080), revision, has("bluray")
	}
	switch {
	case has("bluray720p"):
		return qBluray720, revision, true
	case has("bluray1080p"):
		return qBluray1080, revision, true
	case has("bluray2160p"):
		return qBluray2160, revision, true
	}
	if other := m.find(otherSource, normalized); other != nil {
		switch {
		case group(other, "sdtv") != nil:
			return qSDTV, revision, true
		case group(other, "hdtv") != nil:
			return qHDTV720, revision, true
		}
	}
	return qUnknown, revision, false
}

func pick(condition bool, yes, no quality) quality {
	if condition {
		return yes
	}
	return no
}

// pathExtension mirrors Sonarr's GetPathExtension: the extension of the
// last path segment, or nothing for a name with invalid path characters.
func pathExtension(name string) string {
	if strings.ContainsAny(name, "\"<>|\x00") {
		return ""
	}
	return filepath.Ext(name)
}

func (m *matcher) resolution(name string) int {
	match := m.find(resolutionTag, name)
	alternative := m.find(alternateResolution, name)
	for _, candidate := range []struct {
		name       string
		resolution int
	}{{"R360p", 360}, {"R480p", 480}, {"R540p", 540}, {"R576p", 576}, {"R720p", 720}, {"R1080p", 1080}, {"R2160p", 2160}} {
		if group(match, candidate.name) != nil {
			return candidate.resolution
		}
	}
	if group(alternative, "R2160p") != nil {
		return 2160
	}
	return 0
}

func (m *matcher) revision(name, normalized string) Revision {
	revision := Revision{Version: 1}
	version := m.find(versionTag, normalized)
	found := 0
	if version != nil {
		found, _ = strconv.Atoi(value(version, "version"))
		revision.Version = found
	}
	if m.find(properTag, normalized) != nil {
		revision.Version = pickInt(version != nil, found+1, 2)
	}
	if m.find(repackTag, normalized) != nil {
		revision.Version = pickInt(version != nil, found+1, 2)
		revision.IsRepack = true
	}
	revision.Real = len(m.all(realTag, name))
	return revision
}

func pickInt(condition bool, yes, no int) int {
	if condition {
		return yes
	}
	return no
}

func (m *matcher) releaseGroup(title string) string {
	title = removeExtension(m, strings.TrimSpace(title))
	for _, substitution := range preSubstitutions {
		if m.find(substitution.rule, title) != nil {
			title = m.replace(substitution.rule, title, substitution.with)
			break
		}
	}
	title = m.replace(websitePrefix, title, "")
	title = m.replace(torrentSuffix, title, "")
	if anime := m.find(animeReleaseGroup, title); anime != nil {
		return value(anime, "subgroup")
	}
	title = m.replace(cleanReleaseGroupTag, title, "")
	if matches := m.all(closingExceptionGrp, title); len(matches) > 0 {
		return value(matches[len(matches)-1], "releasegroup")
	}
	if matches := m.all(exactExceptionGroup, title); len(matches) > 0 {
		return value(matches[len(matches)-1], "releasegroup")
	}
	if matches := m.all(releaseGroupTag, title); len(matches) > 0 {
		group := value(matches[len(matches)-1], "releasegroup")
		if _, err := strconv.Atoi(group); err == nil || m.find(invalidReleaseGroup, group) != nil {
			return ""
		}
		return group
	}
	return ""
}
