// SPDX-License-Identifier: GPL-3.0-only
//
// Arr-derived patterns. See NOTICE.arr.md.
package movie

const (
	yearToken    = `(?:18|19|20)[0-9]{2}`
	editionToken = `(?:(?:(?:Recut|Extended|Ultimate)[. -]+)?(?:Director['’]?s|Collector['’]?s|Theatrical|Ultimate|Extended|Despecialized|(?:Special|Rogue|Rouge|Final|Assembly|Imperial|Diamond|Signature|Hunter|Rekall)(?=[. -]+(?:Cut|Edition|Version))|[0-9]{2,3}(?:th)?[. -]+Anniversary)(?:[. -]+(?:Cut|Edition|Version))?(?:[. -]+(?:Extended|Uncensored|Remastered|Unrated|Uncut|Open[. -]?Matte|IMAX|Fan[. -]?Edit))?|Uncensored|Remastered|Unrated|Uncut|Open[. -]?Matte|IMAX|Fan[. -]?Edit|Restored|[234]in1|Criterion(?:[. -]+Collection)?)`
)

var (
	extension        = compile(`\.(?:mkv|mp4|m4v|avi|mov|mpg|mpeg|ts|m2ts|wmv|iso|vob|srt|nzb|torrent)$`)
	websitePrefix    = compile(`^www\.[^\s]+[ ]+-[ ]+`)
	leadingGroup     = compile(`^\[(?<group>[^\[\]\s](?:[^\[\]]*[^\[\]\s])?)\][ .-]*`)
	trackerMarker    = compile(`\[PassThePopcorn\]`)
	hashTag          = compile(`\[(?<hash>[0-9a-f]{8})\]`)
	rejectHashed     = compile(`^(?:[0-9a-z]{32}|[a-z0-9]{24}$|(?-i:[A-Z]{11}[0-9]{3}|[a-z]{12}[0-9]{3})$|Backup[._][0-9]{5,}S[0-9]{2}-[0-9]{2}$|123$|abc(?:$|[-. ]xyz)|b00bs$)`)
	rejectObfuscated = compile(`(?:^|[. \[(-])(?:Obfuscated|Obfuscation|Scrambled)(?=$|[. \])\-])`)
	extraTag         = compile(`\b(?:sample|trailer)\b`)
	episodeTag       = compile(`(?<![\p{L}\p{N}])(?:S[0-9]{1,3}[. ]*E[0-9]{1,4}(?:E[0-9]{1,4})*(?![\p{L}\p{N}])|[0-9]{1,3}x[0-9]{1,3}(?![\p{L}\p{N}])|(?:S|Season[ .-]+)[0-9]{1,3}(?![\p{L}\p{N}]))`)
	dailyTag         = compile(`(?<![0-9])(?:19|20)[0-9]{2}(?<sep>[. -])(?:0[1-9]|1[0-2])\k<sep>(?:0[1-9]|[12][0-9]|3[01])(?![0-9])`)

	// Radarr's bracketed releases and German/TrueFrench tracker naming get
	// priority over the normal year patterns. The anime rules operate after
	// consuming the subgroup, and only allow yearless names with a hash.
	parenthesizedYear = compile(`^(?<title>.*?[^. -])[. -]*\((?<year>` + yearToken + `)\)`)
	animeYear         = compile(`^(?<title>.*?[^. -])[. -]+(?<year>` + yearToken + `)(?![\p{L}\p{N}\]]|[. -]+[0-9]{1,3}\b)`)
	animeVersion      = compile(`^(?<title>[^\[\]]*?[^\[\]. -])[. -]+v[0-9]{1,2}(?=[. \[(]|$)`)
	animeInfo         = compile(`^(?<title>[^\[\]]*?[^\[\]. -])[. -]*[\[(]`)
	trackerLanguage   = compile(`^(?<title>.*?[^. -])[. -]+(?:(?<edition>` + editionToken + `)[. -]+)?(?<!\b(?:Good|The)[. -])(?:German|TrueFrench)\b`)
	editionBeforeYear = compile(`^(?<title>.*?[^. -])[. -]+\(?(?<edition>` + editionToken + `)\)?[. -]+\(?(?<year>` + yearToken + `)\)?(?![\p{L}\p{N}])`)
	plainYear         = compile(`^(?<title>.*?[^. -])[. -]+(?<year>` + yearToken + `)(?![\p{L}\p{N}\]]|[. -]+` + yearToken + `\b)`)
	bracketYear       = compile(`^(?<title>.*?[^. -])[. -]*\[(?<year>` + yearToken + `)\]`)
	secondaryYear     = compile(`^[. -]+[\[(]?(?<year>` + yearToken + `)[\])]?(?=$|[. -])`)
	yearFirst         = compile(`^[\[(]?(?<year>` + yearToken + `)[\])]?[. -]+(?<title>.+)$`)
	alternateTitle    = compile(`[. ]+(?:\([. ]*)?(?:a\.?k\.?a\.?|/)[. ]+`)
	edition           = compile(`\b` + editionToken + `\b`)
	imdbID            = compile(`\b(?<id>tt[0-9]{7,8})\b`)
	tmdbID            = compile(`\btmdb(?:id)?[. -]+(?<id>[0-9]+)\b`)

	// A technical tag can delimit metadata when the title omits the year.
	// The leading separator stays in the title span for trimming.
	qualityBoundary = compile(`\b(?:[0-9]{3,4}[pi]|[0-9]{3,4}x[0-9]{3,4}|WEB[. -]?(?:DL|Rip|Mux)|Blu[. -]?Ray|[xh][. -]?26[45]|HEVC|AVC|HDTV|(?<!HD[-_. ]?)DVD(?:Rip|SCR|-?R|[59])?|BDRip|BRRip|Remux)\b`)

	qualityPrefix = compile(`\b(?:DSR|[SP]D[-. ]?TV|TVRip|UHD)[. -]+$`)

	repost            = compile(`^(?:RP|1|NZBGeek|Obfuscated|Obfuscation|Scrambled|sample|Pre|postbot|xpost|Rakuv[a-z0-9]*|WhiteRev|BUYMORE|AsRequested|AlternativeToRequested|GEROV|Z0iDS3N|Chamele0n|4P|4Planet|AlteZachen|RePACKPOST)$`)
	groupTrackerTag   = compile(`^(?:(?:ettv|eztv|rartv|rarbg|cttv|publichd)(?:\.[a-z]{2,})?|www\.[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,})$`)
	exceptionGroup    = compile(`\b(?<group>Fight-BB|VARYG|E\.N\.D|KRaLiMaRKo|D-Z0N3|BluDragon|HQMUX|YIFY|YTS(?:\.(?:MX|LT|AG))?|DarQ|KCRT|BEN[. ]THE[. ]MEN|TAoE|QxR)\b`)
	bracketGroup      = compile(`[. -]\[(?<group>(?!tmdb(?:id)?-\d+\])[\p{L}\p{N}]+(?:-[\p{L}\p{N}]+)*)\]$`)
	knownBracketGroup = compile(`(?<=[. \[])(?<group>Silence|Ghost|MONOLITH|Tigole|Joy|ImE|UTR|t3nzin|Anime Time|HONE|Vyndros|SEV|Kappa|Natty|RCVR|YOGI|r00t|EDGE2020|Celdra)(?=\]|\))`)
	dashGroup         = compile(`-(?!(?:dl|rip|mux|ray|hd|bit)-)(?<group>[\p{L}\p{N}]+(?:-[\p{L}\p{N}]+)?)(?<!(?:WEB-(?:DL|RIP|MUX)|BLU-RAY|DTS-(?:HD|X|MA|ES)|\bHD-(?:CAM|TS|TC|DVD)|\bC[. ]?M-\d+|\d{1,2}-bit|\b(?:tmdb(?:id)?|tt[0-9]{7,8})-\d+))$`)
	// A source-looking token attached to a complete codec token can be a
	// group name. Keep the codec while excluding that adjacent group.
	codecDashGroup = compile(`\b(?:[xh][. -]?26[45]|AVC|HEVC|AV1|XviD)-(?<group>WEB[. -]?(?:DL|Rip|Mux)|Blu[. -]?Ray|DVD(?:Rip)?|HDTV)$`)
	invalidGroup   = compile(`^(?:[se][0-9]+|[0-9a-f]{8}|[0-9]+|480p|576p|720p|1080p|2160p|hdtv|sdtv|repack|proper|sample|trailer|dl|rip|mux|ray|bit|(?:[xh][. -]?)?26[45]|hevc|avc|web|dvd|bd|uhd|4k|dv|hdr(?:10\+?)?|(?:web|hd|dts|truehd)-[\p{L}\p{N}]+|es|en|cat|eng|jap|ger|fra|fre|ita)$`)

	multi         = compile(`\bMULTI\b`)
	hardcodedSubs = compile(`\b(?:(?<language>\p{L}+(?<!SOFT|MULTI|HORRIBLE))SUBS?|HC|SUBBED)\b`)
)

var (
	sourceRule = compile(`\b(?:(?<bluray>UHD2?BD|HD[-_. ]?DVD|M?Blu[-_. ]?Ray(?:(?:480|720|1080|2160)p)?|BDMux|BDISO|BD25|BD50|BD(?!$))|(?<webdl>WEB[-_. ]?DL(?:mux)?|Amazon[HS]D|iTunesHD|MaxdomeHD|NetflixU?HD|WebHD|HBOMaxHD|DisneyHD|(?:AMZN|ATVP|NF|DP)[. -]WEB[. -](?!Rip))|(?<webrip>WEB[-_. ]?Rip|WEBMux)|(?<hdtv>[HSP]D[-_. ]?TV|DSR|TVRip)|(?<bdrip>BDRip|BRRip|BDLight|UHDBDRip)|(?<dvd>DVD(?:[-_. ]?Rip|-?[R59])?|NTSC|PAL|xvidvd)|(?<screener>DVDSCR(?:EENER)?|SCR(?:EENER)?)|(?<telesync>TS[-_. ]|TELESYNCH?|(?:HD[-_. ]?)?TSRip|HD[-_. ]?TS|PDVD)|(?<telecine>TC|TELECINE|HD[-_. ]?TC)|(?<cam>CAMRip|(?:NEW)?CAM|HD[-_. ]?CAM(?:Rip)?|HQCAM)|(?<workprint>WORKPRINT|WP)|(?<regional>R[0-9]|REGIONAL))\b`)
	// Keep compact disc tags in the quality suffix when a group rule matches them.
	compactDiscQuality = compile(`^(?:BD|M?Blu[-. ]?Ray)(?:2160|1080|720|480)p$`)
	// Acquisition-style shorthand (for example BD2160p) complements QualityParser.
	compactResolution = compile(`(?<!\d)(?<resolution>2160|1080|720|480)p(?!\w)`)
	resolutionRule    = compile(`\b(?:(?<r360>360p)|(?<r480>480[pi]|640x480|848x480)|(?<r540>540p)|(?<r576>576p)|(?<r720>720p|1280x720|960p)|(?<r1080>1080[pi]|1920x1080|1440p|FHD|4kto1080p)|(?<r2160>2160p|3840x2160|4k[-_. ](?:UHD|HEVC|BD|H\.?265)|(?:UHD|HEVC|BD|H\.?265)[-_. ]4k)|(?<r4320>4320p))\b`)
	uhdRule           = compile(`\bUHD\b|\[4K\]`)
	animeBluray       = compile(`bd(?:720|1080|2160)|(?<=[-_. (\[])bd(?=[-_. )\]])`)
	animeWeb          = compile(`\[WEB\]|[\[(]WEB[ .]|\b\d{3,4}p[-. ]WEB\b`)
	rawHD             = compile(`\bRaw[-_. ]?HD\b`)
	remux             = compile(`\b(?:BD[-_. ]?|UHD[-_. ]?)?Remux\b`)
	brdisk            = compile(`^(?!.*\b(?:BDRip|720p|MKV|XviD|[xh][-_. ]?26[45]|(?:BD)?REMUX)\b)(?=.*\b(?:BR[-_. ]?DISK|BD(?:25|50|66|100|ISO)|BDMV|(?:COMPLETE|FULL)[-_. ]+(?:BLU[-_. ]?RAY|UHD)|(?:BLU[-_. ]?RAY|HD[-_. ]?DVD)[-_. ]+(?:ISO|BDMV))\b)`)
	version           = compile(`(?:(?:\d[-. ]?|\[|[. ])v|\b(?:repack|rerip))(?<version>[0-9])(?:[-._ \]]|$)`)
	proper            = compile(`\bproper\b`)
	repack            = compile(`\b(?:repack|rerip)\d?\b`)
	real              = compile(`(?-i:\bREAL\b)`)
	codecRule         = compile(`\b(?:[hx][-_. ]?26[45]|AVC|HEVC|AV1|X-?viD|DivX|MPEG[-_. ]?2|VC[-_. ]?1|VP9)\b`)
	hdrRule           = compile(`\b(?:Dolby[-_. ]?Vision\b|DoVi\b|DV\b|HDR10\+|HDR10Plus\b|HDR10\b|HDR\b|HLG\b)`)
	languageName      = compile(`\b(?:english|eng|ing|french|truefrench|fr|vf[2qfi]?|fre|fra|german|swissgerman|videomann|ger|spanish|español|castellano|esp|spa(?!\(latino\))|italian|ita|japanese|jpn|jap|russian|rus|ru|chinese|mandarin|cantonese|korean|danish|dutch|icelandic|swedish|norwegian|finnish|portuguese|por|polish|hungarian|hun|ukrainian|ukr|thai|turkish|tur|greek|hebrew|hebdub|romanian|slovak|catalan|latvian|bulgarian|bgaudio|arabic|hindi|tamil|telugu|vietnamese)\b(?![-_. ]+subs?\b)`)
	languageTag       = compile(`(?-i:(?<!(?i:sub)[-_. ])\b(?:LT|CZ|PL|BG|SK|DE)\b(?![-_. ]+(?i:subs?)\b))`)
	germanMulti       = compile(`\bML\b`)
)
