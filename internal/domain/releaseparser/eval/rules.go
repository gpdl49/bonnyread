// SPDX-License-Identifier: GPL-3.0-only
//
// Adapted Arr parser expressions. See NOTICE.arr.md for source revisions.
//
// These rules are frozen with the D8 comparison and run only for the TV
// corpora. The structure.* movie rules remain reachable from unhinted TV
// entries. Movie corpora use the runtime parser in internal/domain/releaseparser/arr/movie,
// which is the only maintained movie parser.
package main

var evalPatterns = []patternSpec{
	{id: "preprocess.extension", expression: `\.(?:mkv|mp4|avi|ts|m2ts|wmv|iso|srt|nzb|torrent)$`, ignoreCase: true, hybrid: true},
	{id: "preprocess.tracker_prefix", expression: `^(?:www\.[^ ]+\s*-\s*|\[[^\]]+\][-_. ]*(?=\[))`, ignoreCase: true, hybrid: true, features: []string{"positive lookahead"}},
	{id: "structure.parenthesized_year", expression: `^(?<title>.+?)[. _-]*\((?<year>(?:18|19|20)\d{2})\)(?<quality>.*)$`, hybrid: true},
	{id: "structure.tv_episode", expression: `(?<![\p{L}\p{N}])s(?<season>\d{1,3})[._ ]*e(?<episode>\d{1,4})(?!\d)(?:(?<range>[._ ]*-[._ ]*e?\d{1,4}(?!\d|[pi]\b))|(?<more>(?:[._ ]*e\d{1,4}(?!\d))+))?`, ignoreCase: true, hybrid: true, features: []string{"negative lookbehind", "negative lookahead"}},
	{id: "structure.tv_x_episode", expression: `(?<![\p{L}\p{N}])(?<season>\d{1,3})x(?<episode>\d{1,4})(?!\d|[pi]\b)`, ignoreCase: true, hybrid: true, features: []string{"negative lookbehind", "negative lookahead"}},
	{id: "structure.tv_daily", expression: `(?<!\d)(?<year>19\d\d|20\d\d)(?<sep>[. _-])(?<month>\d{2})\k<sep>(?<day>\d{2})(?!\d)`, hybrid: true, features: []string{"negative lookbehind", "backreference", "negative lookahead"}},
	{id: "structure.tv_season", expression: `(?<![\p{L}\p{N}])(?:s|season[ ._-]+)(?<season>\d{1,3})(?:[ ._]*-[ ._]*s(?<last>\d{1,3}))?(?![\p{L}\p{N}])`, ignoreCase: true, hybrid: true, features: []string{"negative lookbehind", "negative lookahead"}},
	{id: "structure.tv_absolute", expression: `[ ._]+-[ ._]+(?<episode>\d{1,4})(?:v\d+)?(?=[ ._\[(-]|$)`, ignoreCase: true, hybrid: true, features: []string{"positive lookahead"}},
	{id: "structure.digits", expression: `[0-9]+`, hybrid: true},
	{id: "structure.imdb", expression: `\b(?<id>tt[0-9]{7,})\b`, ignoreCase: true, hybrid: true},
	{id: "structure.tmdb", expression: `\btmdb(?:id)?[ ._-]+(?<id>[0-9]+)\b`, ignoreCase: true, hybrid: true},
	{id: "structure.edition", expression: `\b(?:director[’']?s[. _-]+cut|extended(?:[. _-]+cut)?|theatrical(?:[. _-]+cut)?|unrated|criterion(?:[. _-]+collection)?|final[. _-]+cut|special[. _-]+edition)\b`, ignoreCase: true, hybrid: true},

	// QualityParser orders raw/disc/remux and source-specific resolution
	// defaults around the explicit source and resolution matches.
	{id: "quality.source", expression: `\b(?:(?<bluray>UHD2?BD|HD[-_. ]?DVD|M?Blu[-_. ]?Ray|BDMux|BDISO|BD25|BD50|BD(?!$))|(?<webdl>WEB[-_. ]?DL(?:mux)?|Amazon[HS]D|iTunesHD|MaxdomeHD|NetflixU?HD|WebHD|HBOMaxHD|DisneyHD|(?:AMZN|ATVP|NF|DP)[. -]WEB[. -](?!Rip))|(?<webrip>WEB[-_. ]?Rip|WEBMux)|(?<hdtv>[HSP]D[-_. ]?TV|DSR|TVRip)|(?<bdrip>BDRip|BRRip|BDLight|UHDBDRip)|(?<dvd>DVD(?:[-_. ]?Rip|-?[R59])?|NTSC|PAL|xvidvd)|(?<screener>DVDSCR(?:EENER)?|SCR(?:EENER)?)|(?<telesync>TS[-_. ]|TELESYNCH?|(?:HD[-_. ]?)?TSRip|HD[-_. ]?TS|PDVD)|(?<telecine>TC|TELECINE|HD[-_. ]?TC)|(?<cam>CAMRip|(?:NEW)?CAM|HD[-_. ]?CAM(?:Rip)?|HQCAM)|(?<workprint>WORKPRINT|WP)|(?<regional>R[0-9]|REGIONAL))\b`, ignoreCase: true, features: []string{"negative lookahead"}},
	{id: "quality.resolution", expression: `\b(?:(?<r360>360p)|(?<r480>480[pi]|640x480|848x480)|(?<r540>540p)|(?<r576>576p)|(?<r720>720p|1280x720|960p)|(?<r1080>1080[pi]|1920x1080|1440p|FHD|4kto1080p)|(?<r2160>2160p|3840x2160|4k[-_. ](?:UHD|HEVC|BD|H\.?265)|(?:UHD|HEVC|BD|H\.?265)[-_. ]4k)|(?<r4320>4320p))\b`, ignoreCase: true},
	{id: "quality.uhd", expression: `\bUHD\b|\[4K\]`, ignoreCase: true},
	{id: "quality.anime_bluray", expression: `bd(?:720|1080|2160)|(?<=[-_. (\[])bd(?=[-_. )\]])`, ignoreCase: true, features: []string{"positive lookbehind", "positive lookahead"}},
	{id: "quality.anime_web", expression: `\[WEB\]|[\[(]WEB[ .]|\b\d{3,4}p[-. ]WEB\b`, ignoreCase: true},
	{id: "quality.rawhd", expression: `\bRaw[-_. ]?HD\b`, ignoreCase: true},
	{id: "quality.remux", expression: `\b(?:BD[-_. ]?|UHD[-_. ]?)?Remux\b`, ignoreCase: true},
	{id: "quality.brdisk", expression: `^(?!.*\b(?:BDRip|720p|MKV|XviD|[xh][-_. ]?26[45]|(?:BD)?REMUX)\b)(?=.*\b(?:BR[-_. ]?DISK|BD(?:25|50|66|100|ISO)|BDMV|(?:COMPLETE|FULL)[-_. ]+(?:BLU[-_. ]?RAY|UHD)|(?:BLU[-_. ]?RAY|HD[-_. ]?DVD)[-_. ]+(?:ISO|BDMV))\b)`, ignoreCase: true, features: []string{"negative lookahead", "positive lookahead"}},
	{id: "quality.version", expression: `(?:(?:\d[-._ ]?|\[)v|\b(?:repack|rerip))(?<version>[0-9])(?:[-._ \]]|$)`, ignoreCase: true},
	{id: "quality.proper", expression: `\bproper\b`, ignoreCase: true},
	{id: "quality.repack", expression: `\b(?:repack|rerip)\d?\b`, ignoreCase: true},
	{id: "quality.real", expression: `\bREAL\b`},
	{id: "quality.codec", expression: `\b(?:[hx][-_. ]?26[45]|AVC|HEVC|AV1|X-?viD|DivX|MPEG[-_. ]?2|VC[-_. ]?1|VP9)\b`, ignoreCase: true},
	{id: "quality.hdr", expression: `\b(?:Dolby[-_. ]?Vision|DoVi|DV|HDR10\+|HDR10Plus\b|HDR10\b|HDR\b|HLG\b)`, ignoreCase: true},

	// LanguageParser combines names and short tags, accounts for subtitle
	// tags, and recognizes some uppercase tags that collide with words.
	{id: "language.name_or_tag", expression: `\b(?:english|eng|ing|french|truefrench|fr|vf[2qfi]?|fre|fra|german|swissgerman|videomann|ger|spanish|español|castellano|esp|spa(?!\(latino\))|italian|ita|japanese|jpn|jap|russian|rus|ru|chinese|mandarin|cantonese|korean|danish|dutch|icelandic|swedish|norwegian|finnish|portuguese|por|polish|hungarian|hun|ukrainian|ukr|thai|turkish|tur|greek|hebrew|hebdub|romanian|slovak|catalan|latvian|bulgarian|bgaudio|arabic|hindi|tamil|telugu|vietnamese)\b(?![-_. ]+subs?\b)`, ignoreCase: true, features: []string{"negative lookahead"}},
	{id: "language.uppercase_tag", expression: `(?<!(?i:sub)[-_. ])\b(?:LT|CZ|PL|BG|SK|DE)\b(?![-_. ]+(?i:subs?)\b)`, features: []string{"negative lookbehind", "negative lookahead"}},
	{id: "language.german_multi", expression: `\bML\b`, ignoreCase: true},

	// ReleaseGroupParser checks a leading anime group, removes repost tags,
	// tries exception lists, then selects the last valid dash group.
	{id: "group.anime", expression: `^\[(?<group>(?!\s)[^\]]+?(?<!\s))\][ ._-]*`, hybrid: true, features: []string{"negative lookahead", "negative lookbehind"}},
	{id: "group.repost", expression: `(?:-(?:RP|1|NZBGeek|Obfuscated|Obfuscation|Scrambled|sample|Pre|postbot|xpost|Rakuv[a-z0-9]*|WhiteRev|BUYMORE|AsRequested|AlternativeToRequested|GEROV|Z0iDS3N|Chamele0n|4P|4Planet|AlteZachen|RePACKPOST))+$`, ignoreCase: true},
	{id: "group.exceptions_exact", expression: `\b(?<group>Fight-BB|VARYG|E\.N\.D|KRaLiMaRKo|D-Z0N3|BluDragon|HQMUX|YIFY|YTS(?:\.(?:MX|LT|AG))?|DarQ|KCRT|BEN[_. ]THE[_. ]MEN|TAoE|QxR)\b`, ignoreCase: true},
	{id: "group.exceptions_bracket", expression: `(?<=[._ \[])(?<group>Silence|Ghost|MONOLITH|Tigole|Joy|ImE|UTR|t3nzin|Anime Time|HONE|Vyndros|SEV|Kappa|Natty|RCVR|YOGI|r00t|EDGE2020|Celdra)(?=\]|\))`, ignoreCase: true, features: []string{"positive lookbehind", "positive lookahead"}},
	{id: "group.dash_or_bracket", expression: `-(?<group>[\p{L}\p{N}]+(?<part2>-[\p{L}\p{N}]+)?(?!.+?(?:HDTV|SDTV|480p|576p|720p|1080p|2160p)))(?<!(?:WEB-(?:DL|RIP)|BLU-RAY|HDTV|SDTV|480p|576p|720p|1080p|2160p|DTS-(?:HD|X|MA|ES)|-(?:ES|EN|CAT|ENG|JAP|GER|FRA|FRE|ITA|HDRIP)|\d{1,2}-bit|[ ._]\d{4}-\d{2}|-\d{2}|tmdb(?:id)?-\d+|tt\d{7,})(?:\k<part2>)?)(?:\b|[-._ ]|$)|[-._ ]\[(?<group>[\p{L}\p{N}]+)\]$`, ignoreCase: true, features: []string{"negative lookahead", "negative lookbehind", "backreference"}},
	{id: "group.invalid", expression: `^(?:[se]\d+|[0-9a-f]{8}|\d+)$`, ignoreCase: true},
	{id: "group.hash", expression: `\[(?<hash>[0-9a-f]{8})\]`, ignoreCase: true},
}
