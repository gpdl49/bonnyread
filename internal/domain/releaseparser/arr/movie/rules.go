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
	rejectHashed     = compile(`^(?:[0-9a-z]{32}|[a-z0-9]{24}$|(?-i:[A-Z]{11}[0-9]{3}|[a-z]{12}[0-9]{3})$|Backup[._ ][0-9]{5,}S[0-9]{2}-[0-9]{2}$|123$|abc(?:$|[-. ]xyz)|b00bs$)`)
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
	// Radarr's last hashed-anime rule takes a greedy title up to the final
	// opening bracket before the hash; structure() applies it to the text
	// before the hash only.
	animeInfo         = compile(`^(?<title>[^\[\]]*[^\[\]. -])[. -]*[\[(](?=[^\])])`)
	trackerLanguage   = compile(`^(?<title>.*?[^. -])[. -]+(?:(?<edition>` + editionToken + `)[. -]+)?(?<!\b(?:Good|The)[. -])(?:German|TrueFrench)\b`)
	editionBeforeYear = compile(`^(?<title>.*?[^. -])[. -]+\(?(?<edition>` + editionToken + `)\)?[. -]+\(?(?<year>` + yearToken + `)\)?(?![\p{L}\p{N}])`)
	plainYear         = compile(`^(?<title>.*?[^. -])[. -]+(?<year>` + yearToken + `)(?![\p{L}\p{N}\]]|[. -]+` + yearToken + `\b)`)
	bracketYear       = compile(`^(?<title>.*?[^. -])[. -]*\[(?<year>` + yearToken + `)\]`)
	// Radarr's normal year rule also takes a year that opens a bracket
	// holding more metadata ([1987, BDRip], [2004.Remux.1080p]) when no
	// other rule matched: a separator follows the year, but no digit after it.
	openBracketYear = compile(`^(?<title>.*?[^. -])[. -]*\[(?<year>` + yearToken + `)(?=[,. -])(?![,. -][0-9])`)
	// After a German or TrueFrench tracker tag Radarr takes the first
	// year followed by a non-word character or the end, at least one
	// character after the tag.
	trackerYear = compile(`(?<year>(?:19|20)[0-9]{2})(?!p|i|[0-9]|\]|\W[0-9])(?=\W|_|$)`)
	// A year after the first technical tag of a yearless name, accepted
	// with the conservative trailing context of Radarr's last-resort rule.
	lateYear       = compile(`(?<=[-_\W])(?<![)\[!])(?<year>` + yearToken + `)(?!p|i|[0-9]|\]|\W[0-9])(?=\W|_|$)`)
	secondaryYear  = compile(`^[. -]+[\[(]?(?<year>` + yearToken + `)[\])]?(?=$|[. -])`)
	yearFirst      = compile(`^[\[(]?(?<year>` + yearToken + `)[\])]?[. -]+(?<title>.+)$`)
	alternateTitle = compile(`[. ]+(?:\([. ]*)?(?:a\.?k\.?a\.?|/)[. ]+`)
	edition        = compile(`\b` + editionToken + `\b`)
	imdbID         = compile(`\b(?<id>tt[0-9]{7,8})\b`)
	tmdbID         = compile(`\btmdb(?:id)?[. -]+(?<id>[0-9]+)\b`)

	// A technical tag can delimit metadata when the title omits the year.
	// The leading separator stays in the title span for trimming.
	qualityBoundary = compile(`\b(?:[0-9]{3,4}[pi]|[0-9]{3,4}x[0-9]{3,4}|WEB[. -]?(?:DL|Rip|Mux)|Blu[. -]?Ray|[xh][. -]?26[45]|HEVC|AVC|HDTV|(?<!HD[-_. ]?)DVD(?:Rip|SCR|-?R|[59])?|BDRip|BRRip|Remux)\b`)

	qualityPrefix = compile(`\b(?:DSR|[SP]D[-. ]?TV|TVRip|UHD)[. -]+$`)

	repost          = compile(`^(?:RP|1|NZBGeek|Obfuscated|Obfuscation|Scrambled|sample|Pre|postbot|xpost|Rakuv[a-z0-9]*|WhiteRev|BUYMORE|AsRequested|AlternativeToRequested|GEROV|Z0iDS3N|Chamele0n|4P|4Planet|AlteZachen|RePACKPOST)$`)
	groupTrackerTag = compile(`^(?:(?:ettv|eztv|rartv|rarbg|cttv|publichd)(?:\.[a-z]{2,})?|www\.[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,})$`)
	// Radarr's exact exception groups at the pin, plus Fight-BB and KCRT
	// kept from the earlier Sonarr-derived list. The release separators
	// turn Koten_Gars into Koten Gars; releaseGroup restores the underscore.
	exceptionGroup    = compile(`\b(?<group>Fight-BB|KCRT|KRaLiMaRKo|E\.N\.D|D-Z0N3|Koten[ ]Gars|BluDragon|ZØNEHD|HQMUX|VARYG|YIFY|YTS(?:\.(?:MX|LT|AG))?|TMd|Eml HDTeam|LMain|DarQ|BEN[. ]THE[. ]MEN|TAoE|QxR|126811)\b`)
	bracketGroup      = compile(`[. -]\[(?<group>(?!tmdb(?:id)?-\d+\])[\p{L}\p{N}]+(?:-[\p{L}\p{N}]+)*)\]$`)
	knownBracketGroup = compile(`(?<=[. \[])(?<group>Silence|afm72|Panda|Ghost|MONOLITH|Tigole|Joy|ImE|UTR|t3nzin|Anime Time|Project Angel|Hakata Ramen|HONE|GiLG|Vyndros|SEV|Garshasp|Kappa|Natty|RCVR|SAMPA|YOGI|r00t|EDGE2020|RZeroX|FreetheFish|Anna|Bandi|Qman|theincognito|HDO|DusIctv|DHD|CtrlHD|-ZR-|ADC|XZVN|RH|Kametsu|Celdra)(?=\]|\))`)
	dashGroup         = compile(`-(?!(?:dl|rip|mux|ray|hd|bit)-)(?<group>[\p{L}\p{N}]+(?:-[\p{L}\p{N}]+)?)(?<!(?:WEB-(?:DL|RIP|MUX)|BLU-RAY|DTS-(?:HD|X|MA|ES)|\bHD-(?:CAM|TS|TC|DVD)|\bC[. ]?M-\d+|\d{1,2}-bit|\b(?:tmdb(?:id)?|tt[0-9]{7,8})-\d+))$`)
	// Radarr also reads groups before trailing annotations. The matcher
	// scans only after the final resolution token to avoid retrying a
	// lookahead over the same suffix at every dash.
	inlineGroup     = compile(`-(?<group>[a-z0-9]+(?<second>-[a-z0-9]+)?)(?<!(?:WEB-(?:DL|Rip)|Blu-Ray|480p|576p|720p|1080p|2160p|DTS-(?:HD|X|MA|ES)|-(?:ES|EN|CAT|ENG|JAP|GER|FRA|FRE|ITA|HDRip)|\d{1,2}-bit|[ ._]\d{4}-\d{2}|-\d{2}|tmdb(?:id)?-\d+|tt\d{7,8})(?:\k<second>)?)(?:\b|[-._ ])`)
	groupResolution = compile(`(?:480p|576p|720p|1080p|2160p)`)
	// A source-looking token attached to a complete codec token can be a
	// group name. Keep the codec while excluding that adjacent group.
	codecDashGroup = compile(`\b(?:[xh][. -]?26[45]|AVC|HEVC|AV1|XviD)-(?<group>WEB[. -]?(?:DL|Rip|Mux)|Blu[. -]?Ray|DVD(?:Rip)?|HDTV)$`)
	// As in Radarr, a language tag (-ENG) with an optional second part
	// (-ENG-2) is not a group.
	invalidGroup = compile(`^(?:[se][0-9]+|[0-9a-f]{8}|[0-9]+|480p|576p|720p|1080p|2160p|hdtv|sdtv|repack|proper|sample|trailer|dl|rip|mux|ray|bit|(?:[xh][. -]?)?26[45]|hevc|avc|web|dvd|bd|uhd|4k|dv|hdr(?:10\+?)?|(?:web|hd|dts|truehd)-[\p{L}\p{N}]+|(?:es|en|cat|eng|jap|ger|fra|fre|ita)(?:-[\p{L}\p{N}]+)?)$`)

	multi         = compile(`\bMULTI\b`)
	hardcodedSubs = compile(`\b(?:(?<language>\p{L}+(?<!SOFT|MULTI|HORRIBLE))SUBS?|HC|SUBBED)\b`)
)

var (
	// Keep compact disc tags out of release groups.
	compactDiscQuality = compile(`^(?:BD|M?Blu[-. ]?Ray)(?:2160|1080|720|480)p$`)
	// Acquisition-style shorthand (for example BD2160p) counts as a named
	// resolution when deciding whether the quality's resolution was inferred.
	compactResolution = compile(`(?<!\d)(?<resolution>2160|1080|720|480)p(?!\w)`)
	codecRule         = compile(`\b(?:[hx][-_. ]?26[45]|AVC|HEVC|AV1|X-?viD|DivX|MPEG[-_. ]?2|VC[-_. ]?1|VP9)\b`)
	hdrRule           = compile(`\b(?:Dolby[-_. ]?Vision\b|DoVi\b|DV\b|HDR10\+|HDR10Plus\b|HDR10\b|HDR\b|HLG\b)`)
	// The names and tags after "vietnamese" follow the pinned Radarr
	// LanguageParser (its substring names and LanguageRegex tags for Telugu,
	// Latvian, Urdu, Romansh, Mongolian and Georgian), word-bounded here.
	// So do its dubbed tags (RoDubbed, HebDubbed, PLDUB and LEKPL in either
	// order), Catalan spellings, VIE, KOR and a counted Ukrainian track
	// (2xUkr), read by languageCode with separators dropped.
	languageName = compile(`\b(?:english|eng|ing|french|truefrench|fr|vf[2qfi]?|fre|fra|german|swissgerman|videomann|ger|spanish|español|castellano|esp|spa(?!\(latino\))|italian|ita|japanese|jpn|jap|russian|rus|ru|chinese|mandarin|cantonese|korean|danish|dutch|icelandic|swedish|norwegian|finnish|portuguese|por|polish|hungarian|hun|ukrainian|(?:[0-9]x)?ukr|thai|turkish|tur|greek|hebrew|hebdub(?:bed)?|romanian|rodubbed|slovak|catalan|catala|catalán|català|latvian|bulgarian|bgaudio|arabic|hindi|tamil|telugu|vietnamese|vie|kor|pl[-_. ]?dub|dub[-_. ]?pl|lek[-_. ]?pl|pl[-_. ]?lek|persian|bengali|malayalam|kannada|albanian|afrikaans|marathi|tagalog|tel|lat|lav|lv|urdu|romansh|rumantsch|romansch|mongolian|khalkha|georgian|geo|ka|kat)\b(?![-_. ]+subs?\b)`)
	// Radarr's case-sensitive tags, including EN and ES (not after DTS).
	languageTag = compile(`(?-i:(?<!(?i:sub)[-_. ])\b(?:LT|CZ|PL|BG|SK|DE|EN|(?<!DTS[-_. ])ES)\b(?![-_. ]+(?i:subs?)\b))`)
	germanMulti = compile(`\bML\b`)
)

// Revision rules follow Radarr's QualityParser.ParseQualityModifiers at the
// pin (see revisionOf).
var (
	version = compile(`\d[-._ ]?v(?<version>\d)[-._ ]|\[v(?<version>\d)\]|repack(?<version>\d)|rerip(?<version>\d)`)
	proper  = compile(`\bproper\b`)
	repack  = compile(`\b(?:repack\d?|rerip\d?)\b`)
	real    = compile(`(?-i:\bREAL\b)`)
)
