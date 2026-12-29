// SPDX-License-Identifier: GPL-3.0-only
//
// Port of the pinned Radarr QualityParser decision tree. See NOTICE.arr.md.
package movie

import (
	"slices"
	"strings"

	"github.com/dlclark/regexp2"
)

// quality is a Radarr Quality projected onto Bonnyread's vocabulary. A zero
// resolution means Radarr's quality carries no resolution (DVD, CAM, ...).
type quality struct {
	source     string
	resolution int
	modifier   string
}

var (
	qUnknown    = quality{"", 0, "none"}
	qWorkprint  = quality{"workprint", 0, "none"}
	qCAM        = quality{"cam", 0, "none"}
	qTelesync   = quality{"telesync", 0, "none"}
	qTelecine   = quality{"telecine", 0, "none"}
	qDVDSCR     = quality{"dvd", 480, "screener"}
	qRegional   = quality{"dvd", 480, "regional"}
	qSDTV       = quality{"hdtv", 480, "none"}
	qDVD        = quality{"dvd", 0, "none"}
	qDVDR       = quality{"dvd", 480, "remux"}
	qBRDISK     = quality{"bluray", 1080, "brdisk"}
	qRawHD      = quality{"hdtv", 1080, "rawhd"}
	qWEBDL720p  = quality{"webdl", 720, "none"}
	qBluray720p = quality{"bluray", 720, "none"}
)

func tvQuality(resolution int) quality     { return quality{"hdtv", resolution, "none"} }
func webdlQuality(resolution int) quality  { return quality{"webdl", resolution, "none"} }
func webripQuality(resolution int) quality { return quality{"webrip", resolution, "none"} }
func blurayQuality(resolution int) quality { return quality{"bluray", resolution, "none"} }
func remuxQuality(resolution int) quality  { return quality{"bluray", resolution, "remux"} }

var (
	qualitySource = compile(`\b(?:` +
		`(?<bluray>M?Blu[-_. ]?Ray|HD[-_. ]?DVD|BD(?!$)|UHD2?BD|BDISO|BDMux|BD25|BD50|BR[-_. ]?DISK)|` +
		`(?<webdl>WEB[-_. ]?DL(?:mux)?|AmazonHD|AmazonSD|iTunesHD|MaxdomeHD|NetflixU?HD|WebHD|HBOMaxHD|DisneyHD|[. ]WEB[. ](?:[xh][ .]?26[45]|AVC|HEVC|DDP?5[. ]1)|[. ](?-i:WEB)$|(?:\d{3,4}0p)[-. ](?:Hybrid[-_. ]?)?WEB[-. ]|[-. ]WEB[-. ]\d{3,4}0p|\b\s\/\sWEB\s\/\s\b|(?:AMZN|NF|DP)[. -]WEB[. -](?!Rip))|` +
		`(?<webrip>WebRip|Web-Rip|WEBMux)|` +
		`(?<hdtv>HDTV)|` +
		`(?<bdrip>BDRip|BDLight|HD[-_. ]?DVDRip|UHDBDRip)|` +
		`(?<brrip>BRRip)|` +
		`(?<dvdr>\d?x?M?DVD-?[R59])|` +
		`(?<dvd>DVD(?!-R)|DVDRip|xvidvd)|` +
		`(?<dsr>WS[-_. ]DSR|DSR)|` +
		`(?<regional>R[0-9]{1}|REGIONAL)|` +
		`(?<scr>SCR|SCREENER|DVDSCR|DVDSCREENER)|` +
		`(?<ts>TS[-_. ]|TELESYNCH?|HD-TS|HDTS|PDVD|TSRip|HDTSRip)|` +
		`(?<tc>TC|TELECINE|HD-TC|HDTC)|` +
		`(?<cam>CAMRIP|(?:NEW)?CAM|HD-?CAM(?:Rip)?|HQCAM)|` +
		`(?<wp>WORKPRINT|WP)|` +
		`(?<pdtv>PDTV)|` +
		`(?<sdtv>SDTV)|` +
		`(?<tvrip>TVRip)` +
		`)(?:\b|$|[ .])`)
	qualityRawHD = compile(`\b(?<rawhd>RawHD|Raw[-_. ]HD)\b`)
	qualityMPEG2 = compile(`(?-i:\b(?<mpeg2>MPEG[-_. ]?2)\b)`)
	// Radarr's German remux alternative,
	// ((?<=\d{4}).*German.*([DM]L)?)(?=.*\b(AVC|HEVC|VC[_. -]?1|MVC|MPEG[_. -]?2))(?=.*Blu-?ray),
	// backtracks cubically on long names. isGermanRemux evaluates the same
	// predicate with these linear scans.
	germanRemuxYear   = compile(`(?<=\d{4})`)
	germanRemuxCodec  = compile(`\b(?:AVC|HEVC|VC[_. -]?1|MVC|MPEG[_. -]?2)`)
	germanRemuxBluray = compile(`Blu-?ray`)

	// Radarr's BRDISKRegex nests unbounded lookaheads and backtracks
	// quadratically or worse on long names. isBRDisk evaluates the same
	// predicate as a fixed sequence of linear scans; see its comments.
	brdiskExcluded       = compile(`\b(?:(?<!HD[._ -]|HD)DVD|BDRip|720p|MKV|XviD|WMV|d3g|(?:BD)?REMUX|[xh][-_. ]?26[45])\b`)
	brdiskWordStart      = compile(`^\w`)
	brdisk1080p          = compile(`1080p`)
	brdiskHEVC           = compile(`HEVC`)
	brdiskGerman         = compile(`\bGerman`)
	brdiskGermanPlain    = compile(`German`)
	brdiskDML            = compile(`[DM]L\b`)
	brdiskAfterYear      = compile(`(?<=\d{4})\b`)
	brdiskRemuxCodec     = compile(`\b(?:AVC|HEVC|VC[-_. ]?1|MVC|MPEG[-_. ]?2)\b`)
	brdiskDisc           = compile(`\b(?:Blu[-_. ]?ray|BD|HD[-_. ]?DVD)\b`)
	brdiskDiscCodec      = compile(`\b(?:AVC|HEVC|VC[-_. ]?1|MVC|MPEG[-_. ]?2|BDMV|ISO)\b`)
	brdiskMarker         = compile(`\b(?:3D[-_. ]?BD|BR[-_. ]?DISK|Full[-_. ]?Blu[-_. ]?ray)`)
	brdiskComplete       = compile(`\b(?:COMPLETE|Dis[ck]\b)`)
	brdiskBluray         = compile(`Blu[-_. ]?ray|HD[-_. ]?DVD`)
	brdiskSize           = compile(`(?:BD|UHD)[-_. ]?(?:25|50|66|100|ISO)`)
	qualityResolution    = compile(`\b(?:(?<r360>360p)|(?<r480>480p|480i|640x480|848x480)|(?<r540>540p)|(?<r576>576p)|(?<r720>720p|1280x720|960p)|(?<r1080>1080p|1920x1080|1440p|FHD|1080i|4kto1080p)|(?<r2160>2160p|3840x2160|4k[-_. ](?:UHD|HEVC|BD|H\.?265)|(?:UHD|HEVC|BD|H\.?265)[-_. ]4k))\b`)
	qualityAltResolution = compile(`\b(?<r2160>UHD)\b|(?<r2160>\[4K\])`)
	qualityCodec         = compile(`\b(?:(?<x264>x264)|(?<h264>h264)|(?<xvidhd>XvidHD)|(?<xvid>X-?vid)|(?<divx>divx))\b`)
	qualityOtherSource   = compile(`(?<hdtv>HD[-_. ]TV)|(?<sdtv>SD[-_. ]TV)`)
	qualityAnimeBluray   = compile(`bd(?:720|1080|2160)|(?<=[-_. (\[])bd(?=[-_. )\]])`)
	qualityAnimeWebDL    = compile(`\[WEB\]|[\[\(]WEB[ .]`)
	qualityHighDefPDTV   = compile(`hr[-_. ]ws`)
	qualityRemux         = compile(`(?:[_. \[]|\d{4}p-|\bHybrid-)(?<remux>(?:(BD|UHD)[-_. ]?)?Remux)\b|(?<remux>(?:(BD|UHD)[-_. ]?)?Remux[_. ]\d{4}p)`)
)

// extensionQualities mirrors Radarr's MediaFileExtensions table.
var extensionQualities = func() map[string]quality {
	table := map[string]quality{".webm": qUnknown, ".img": qDVD, ".iso": qDVD, ".vob": qDVD,
		".mkv": qWEBDL720p, ".mk3d": qWEBDL720p, ".m2ts": qBluray720p}
	for _, extension := range strings.Fields(".m4v .3gp .nsv .ty .strm .rm .rmvb .m3u .ifo .mov .qt .divx .xvid .bivx .nrg .pva .wmv .asf .asx .ogm .ogv .m2v .avi .bin .dat .dvr-ms .mpg .mpeg .mp4 .avc .vp3 .svq3 .nuv .viv .dv .fli .flv .wpl .ts .wtv") {
		table[extension] = qSDTV
	}
	return table
}()

func extensionQuality(extension string) quality {
	if value, ok := extensionQualities[strings.ToLower(extension)]; ok {
		return value
	}
	return qUnknown
}

// pathExtension follows .NET Path.GetExtension: the suffix from the last dot
// of the last path segment, empty when the dot ends the name.
func pathExtension(name string) string {
	segment := name[strings.LastIndexAny(name, "/")+1:]
	index := strings.LastIndexByte(segment, '.')
	if index < 0 || index == len(segment)-1 {
		return ""
	}
	return segment[index:]
}

// stringExtension follows Radarr's GetPathExtension string helper, which does
// not stop at path separators.
func stringExtension(name string) string {
	index := strings.LastIndexByte(name, '.')
	if index < 0 || index == len(name)-1 {
		return ""
	}
	return name[index:]
}

// parseQuality runs Radarr's QualityParser.ParseQuality on the whole title.
func (m *matcher) parseQuality(name string) quality {
	name = strings.TrimSpace(name)
	if name == "" {
		return qUnknown
	}
	result := m.parseQualityName(name)
	if result == qUnknown && !strings.ContainsRune(name, 0) {
		result = extensionQuality(pathExtension(name))
	}
	return result
}

func groupMatched(match *regexp2.Match, name string) bool {
	if match == nil {
		return false
	}
	group := match.GroupByName(name)
	return group != nil && len(group.Captures) > 0
}

func (m *matcher) parseQualityName(name string) quality {
	normalized := []rune(strings.TrimSpace(strings.ReplaceAll(name, "_", " ")))
	lower := strings.ToLower(string(normalized))
	contains := func(token string) bool { return strings.Contains(lower, token) }

	sourceMatches := m.all(qualitySource, normalized)
	var source *regexp2.Match
	if len(sourceMatches) != 0 {
		source = sourceMatches[len(sourceMatches)-1]
	}
	resolution := m.qualityResolution(normalized)
	codec := m.find(qualityCodec, normalized)
	remux := m.find(qualityRemux, normalized) != nil || m.isGermanRemux(normalized)
	brdisk := m.isBRDisk(normalized)

	if m.find(qualityRawHD, normalized) != nil && !brdisk {
		return qRawHD
	}

	if source != nil {
		switch {
		case groupMatched(source, "bluray"):
			switch {
			case brdisk:
				return qBRDISK
			case groupMatched(codec, "xvid") || groupMatched(codec, "divx"):
				return blurayQuality(480)
			case resolution == 2160 && remux:
				return remuxQuality(2160)
			case resolution == 2160:
				return blurayQuality(2160)
			case resolution == 1080 && remux:
				return remuxQuality(1080)
			case resolution == 1080:
				return blurayQuality(1080)
			case resolution == 720:
				return blurayQuality(720)
			case resolution == 576:
				return blurayQuality(576)
			case resolution == 360 || resolution == 480 || resolution == 540:
				return blurayQuality(480)
			case remux:
				return remuxQuality(1080)
			}
			return blurayQuality(720)
		case groupMatched(source, "webdl"):
			switch resolution {
			case 2160, 1080, 720:
				return webdlQuality(resolution)
			}
			if strings.Contains(name, "[WEBDL]") {
				return webdlQuality(720)
			}
			return webdlQuality(480)
		case groupMatched(source, "webrip"):
			switch resolution {
			case 2160, 1080, 720:
				return webripQuality(resolution)
			}
			return webripQuality(480)
		case groupMatched(source, "scr"):
			return qDVDSCR
		case groupMatched(source, "cam"):
			return qCAM
		case groupMatched(source, "ts"):
			telesync := qTelesync
			telesync.resolution = resolution
			return telesync
		case groupMatched(source, "tc"):
			return qTelecine
		case groupMatched(source, "wp"):
			return qWorkprint
		case groupMatched(source, "regional"):
			return qRegional
		case groupMatched(source, "hdtv"):
			if m.find(qualityMPEG2, normalized) != nil {
				return qRawHD
			}
			switch resolution {
			case 2160, 1080, 720:
				return tvQuality(resolution)
			}
			if strings.Contains(name, "[HDTV]") {
				return tvQuality(720)
			}
			return qSDTV
		case groupMatched(source, "bdrip") || groupMatched(source, "brrip"):
			switch resolution {
			case 720, 1080, 2160, 576:
				return blurayQuality(resolution)
			}
			return blurayQuality(480)
		case groupMatched(source, "dvdr"):
			return qDVDR
		case groupMatched(source, "dvd"):
			return qDVD
		case groupMatched(source, "pdtv") || groupMatched(source, "sdtv") ||
			groupMatched(source, "dsr") || groupMatched(source, "tvrip"):
			switch {
			case resolution == 1080 || contains("1080p"):
				return tvQuality(1080)
			case resolution == 720 || contains("720p"):
				return tvQuality(720)
			case m.find(qualityHighDefPDTV, normalized) != nil:
				return tvQuality(720)
			}
			return qSDTV
		}
	}

	if source == nil && remux && resolution != 0 {
		switch resolution {
		case 480:
			return blurayQuality(480)
		case 720:
			return blurayQuality(720)
		case 2160:
			return remuxQuality(2160)
		case 1080:
			return remuxQuality(1080)
		}
	}

	if m.find(qualityAnimeBluray, normalized) != nil {
		switch {
		case resolution == 360 || resolution == 480 || resolution == 540 || resolution == 576 || contains("480p"):
			return qDVD
		case resolution == 1080 || contains("1080p"):
			if remux {
				return remuxQuality(1080)
			}
			return blurayQuality(1080)
		case resolution == 2160 || contains("2160p"):
			if remux {
				return remuxQuality(2160)
			}
			return blurayQuality(2160)
		case remux && resolution != 720:
			return remuxQuality(1080)
		}
		return blurayQuality(720)
	}

	if m.find(qualityAnimeWebDL, normalized) != nil {
		switch {
		case resolution == 360 || resolution == 480 || resolution == 540 || resolution == 576 || contains("480p"):
			return webdlQuality(480)
		case resolution == 1080 || contains("1080p"):
			return webdlQuality(1080)
		case resolution == 2160 || contains("2160p"):
			return webdlQuality(2160)
		}
		return webdlQuality(720)
	}

	if resolution != 0 {
		known := ""
		modifier := "none"
		if remux {
			known, modifier = "bluray", "remux"
		} else if value := extensionQuality(stringExtension(name)); value != qUnknown {
			known = value.source
		}
		target := resolution
		switch resolution {
		case 360, 480, 540, 576:
			target = 480
		}
		if known == "" {
			if target == 480 {
				return qSDTV
			}
			return tvQuality(target)
		}
		return findBySourceAndResolution(known, target, modifier)
	}

	// Deliberate divergence: Radarr returns SDTV for a bare x264 tag with no
	// source or resolution. No pinned Radarr fixture asserts it, and a codec
	// alone says nothing about the source, so Bonnyread keeps Unknown
	// (internal/domain/evaluation/quality TestDeriveFromParsedTitles).

	if contains("848x480") {
		// Radarr compares "dvd" case-sensitively here.
		switch {
		case strings.Contains(string(normalized), "dvd"):
			return qDVD
		case contains("bluray"):
			return blurayQuality(480)
		}
		return qSDTV
	}
	for _, candidate := range []struct {
		token      string
		resolution int
	}{{"1280x720", 720}, {"1920x1080", 1080}} {
		if contains(candidate.token) {
			if contains("bluray") {
				return blurayQuality(candidate.resolution)
			}
			return tvQuality(candidate.resolution)
		}
	}
	for _, candidate := range []struct {
		token      string
		resolution int
	}{{"bluray720p", 720}, {"bluray1080p", 1080}, {"bluray2160p", 2160}} {
		if contains(candidate.token) {
			return blurayQuality(candidate.resolution)
		}
	}

	if match := m.find(qualityOtherSource, normalized); match != nil {
		if groupMatched(match, "sdtv") {
			return qSDTV
		}
		if groupMatched(match, "hdtv") {
			return tvQuality(720)
		}
	}
	return qUnknown
}

func (m *matcher) qualityResolution(name []rune) int {
	match := m.find(qualityResolution, name)
	alternative := m.find(qualityAltResolution, name)
	for _, resolution := range []struct {
		group string
		value int
	}{{"r360", 360}, {"r480", 480}, {"r540", 540}, {"r576", 576}, {"r720", 720}, {"r1080", 1080}} {
		if groupMatched(match, resolution.group) {
			return resolution.value
		}
	}
	if groupMatched(match, "r2160") || groupMatched(alternative, "r2160") {
		return 2160
	}
	return 0
}

// findBySourceAndResolution follows Radarr's QualityFinder for the sources
// that reach it: an extension-derived source (TV, DVD, WEBDL or BLURAY
// without a modifier) or a remux at a non-1080p/2160p resolution.
func findBySourceAndResolution(source string, resolution int, modifier string) quality {
	switch {
	case source == "bluray" && modifier == "remux" && (resolution == 1080 || resolution == 2160):
		return remuxQuality(resolution)
	case modifier == "remux":
		// No same-or-higher-source remux exists at this resolution.
		return qUnknown
	case source == "dvd":
		// DVD has no resolution-specific unmodified quality.
		return qDVD
	}
	return quality{source, resolution, "none"}
}

// isBRDisk is Radarr's BRDISKRegex:
//
//	^(?!.*\b(EXCLUSION)\b)(DISC_AND_CODEC|^(?=.*\b(MARKER)))).*
//
// Every lookahead starts at the beginning of the name, so each branch
// reduces to the existence of tokens in order. A branch anchored with ^
// inside \b(...)\b additionally needs a word character at the start.
func (m *matcher) isBRDisk(name []rune) bool {
	wordStart := m.find(brdiskWordStart, name) != nil
	// Exclusions: plain tokens; 1080p together with HEVC; German followed
	// by a [DM]L tag; or German after a four-digit run, followed by a
	// bounded video codec token.
	if m.find(brdiskExcluded, name) != nil ||
		wordStart && m.find(brdisk1080p, name) != nil && m.find(brdiskHEVC, name) != nil {
		return false
	}
	if german := m.find(brdiskGerman, name); german != nil &&
		m.findFrom(brdiskDML, name, german.Index+german.Length) != nil {
		return false
	}
	if year := m.find(brdiskAfterYear, name); year != nil {
		if german := m.findFrom(brdiskGermanPlain, name, year.Index); german != nil &&
			m.findFrom(brdiskRemuxCodec, name, german.Index+german.Length) != nil {
			return false
		}
	}
	// A disc source together with a disc video codec or container.
	if m.find(brdiskDisc, name) != nil && m.find(brdiskDiscCodec, name) != nil {
		return true
	}
	// Disc markers: 3D BD, BR-DISK or Full Blu-ray; COMPLETE or Disc/Disk
	// with Blu-ray or HD DVD anywhere; or a disc size tag.
	return m.find(brdiskMarker, name) != nil ||
		m.find(brdiskComplete, name) != nil && m.find(brdiskBluray, name) != nil ||
		wordStart && m.find(brdiskSize, name) != nil
}

// isGermanRemux reports whether, on one line, German follows a four-digit run
// and both a disc video codec and Blu-ray follow German. The first such run
// and the first German after it leave the most room for the other two.
func (m *matcher) isGermanRemux(name []rune) bool {
	for {
		end := slices.Index(name, '\n')
		line := name
		if end >= 0 {
			line = name[:end]
		}
		if year := m.find(germanRemuxYear, line); year != nil {
			if german := m.findFrom(brdiskGermanPlain, line, year.Index); german != nil {
				after := german.Index + german.Length
				if m.findFrom(germanRemuxCodec, line, after) != nil && m.findFrom(germanRemuxBluray, line, after) != nil {
					return true
				}
			}
		}
		if end < 0 {
			return false
		}
		name = name[end+1:]
	}
}
