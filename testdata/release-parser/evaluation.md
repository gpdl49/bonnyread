# D8 release parser comparison

**Keep the Arr cascade on regexp2 as the D8 fallback.** On the pinned Arr
projection, the hybrid lost on source, resolution, modifier and release group
for both media kinds, and on Sonarr language. Its Radarr movie structure score
was higher (56/124 vs. 51/124), but EVL-017 requires agreement at least as
high on every attribute axis. The cascade also matched more of the projected
cases overall (948/1,541 vs. 542/1,541). Neither candidate demonstrated a path
to 100% agreement on the full reference suites. OPN-019 remains open and
RDM-013 has a measured partial result under the existing fallback.

The per-kind, per-axis comparison of stock rls with the runtime parsers on
the current pins is in [attribute-agreement.md](attribute-agreement.md)
(2026-12-25). It supersedes the D8 rls attribute rows here for OPN-019.

## Candidates and measurement

- `stock-rls` calls the autobrr fork at `v0.8.1` and uses the baseline
  projection. It receives a title and projects the single season and episode
  supplied by the fork, where available.
- `arr-cascade` uses the four acquisition regexp2 expressions frozen at PR #6’s
  comparison baseline. It uses those expressions for movie title/year, resolution,
  WEB-DL and H.264, alongside a limited port of Arr's ordered TV numbering,
  QualityParser, LanguageParser and ReleaseGroupParser behavior. The evaluation
  adds codec and HDR tag detection for the synthetic comparisons. It projects
  recognized TV forms and common movie IDs and editions. The port shares
  a rule set across the two media kinds, uses supplied kind hints when
  available and tries TV numbering before movie rules on unhinted input.
  See the [port's source and license notices](../../internal/domain/releaseparser/eval/NOTICE.arr.md).
- `rls-hybrid` uses the same rls attribute projection as stock. It uses the
  recognized cascade numbering and date fields, tries the cascade for a
  missing title and movie editions, and adds movie IDs from the cascade. It
  retains stock observations if the cascade finds no applicable structure.
- `runtime-movie` runs the movie parser called by acquisition and projects its
  typed results onto the movie corpus axes. [Runtime rules and notices](../../internal/domain/releaseparser/arr/movie/NOTICE.arr.md)

### Maintained path

The runtime parser in `internal/domain/releaseparser/arr/movie` is the only maintained
movie parser. The evaluator scores movie corpora only through
`releaseparser.MovieFacts`, the adapter used for `runtime-movie`. The three D8
candidates are frozen and score TV corpora only. Their movie rows below
(stock rls, Arr cascade and rls hybrid on the synthetic and Radarr movie
corpora) are recorded evidence. Revision
`d8d47d09a6bbb042828b96645ee4413b0e2ec3d5` is the last to score movie corpora
with them, and it reproduces the recorded Radarr aggregates byte for byte
(see [Reproduce](#reproduce)).

The cascade's movie rules (`structure.parenthesized_year`, `structure.edition`,
`structure.imdb`, `structure.tmdb` and the movie branch in `cascade.go`) are
marked frozen rather than deleted. Unhinted Sonarr entries without TV
numbering fall through to them, so removing them would change the frozen TV
results. Kept this way, the change leaves no unreachable code. Deleting only
the movie scoring loop removes the duplicate movie path from the maintained
evaluation.

One untimed pass and one timed pass per candidate and corpus, in corpus order.
Samples cover the adapter call, including regex matching, tokenization where
applicable, and Go projection. Compilation, source loading, fixture reading
and comparison are outside the timed calls. Percentiles use nearest rank.
This was a single run on 2026-12-14 on an Apple M1 Pro (8 performance and 2
efficiency cores), macOS 27.2.1 (26B131), Go 1.27.4 darwin/arm64,
`GOMAXPROCS=1`. Each synthetic p99 is the maximum from 32 or 34 samples.
Use the latency measurements as observations for these projections on this host.

## Agreement

Structure is the fraction of cases with structure assertions whose asserted
fields all matched. Attribute columns count matching assertions out of all
assertions for that axis and kind. Combined requires every asserted field in a
case to match. Unsupported observations count as failures. A dash means the
projection contains zero assertions for that axis. The 12 PR #6 candidate/corpus runs recorded zero parse errors and zero invalid
observations.

| Corpus | Candidate | Structure | Source | Resolution | Modifier | Codec | HDR | Language | Group | Revision | Combined | p50 / p99 (µs) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Synthetic movie | stock rls | 28/33 (84.8%) | 31/31 | 28/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 27/34 | 153.000 / 260.208 |
| Synthetic movie | Arr cascade | 31/33 (93.9%) | 30/31 | 27/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 29/34 | 52.666 / 89.916 |
| Synthetic movie | rls hybrid | 29/33 (87.9%) | 31/31 | 28/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 28/34 | 169.875 / 275.416 |
| Synthetic movie | Runtime movie (historical) | 33/33 (100.0%) | 31/31 | 28/28 | 5/5 | 32/32 | 4/4 | 6/6 | 32/32 | 4/4 | 34/34 | 59.750 / 97.500 |
| Synthetic movie | Runtime movie (parity) | 39/39 (100.0%) | 36/36 | 34/34 | 6/6 | 32/32 | 4/4 | 7/7 | 42/42 | 4/4 | 46/46 | 67.791 / 231.125 |
| Synthetic TV | stock rls | 21/32 (65.6%) | 25/25 | 29/29 | 2/2 | 27/27 | 2/2 | 3/3 | 27/31 | 5/5 | 21/32 | 268.708 / 465.458 |
| Synthetic TV | Arr cascade | 32/32 (100.0%) | 25/25 | 29/29 | 2/2 | 27/27 | 2/2 | 3/3 | 31/31 | 5/5 | 31/32 | 53.667 / 178.334 |
| Synthetic TV | rls hybrid | 31/32 (96.9%) | 25/25 | 29/29 | 2/2 | 27/27 | 2/2 | 3/3 | 27/31 | 5/5 | 27/32 | 146.833 / 209.250 |
| Sonarr TV | stock rls | 0/524 (0.0%) | 128/260 | 185/260 | 241/256 | — | — | 4/9 | 66/204 | — | 167/996 | 187.209 / 579.791 |
| Sonarr TV | Arr cascade | 178/524 (34.0%) | 238/260 | 225/260 | 244/256 | — | — | 7/9 | 190/204 | — | 579/996 | 58.625 / 140.708 |
| Sonarr TV | rls hybrid | 150/524 (28.6%) | 128/260 | 185/260 | 241/256 | — | — | 4/9 | 66/204 | — | 317/996 | 199.750 / 695.083 |
| Radarr movie | stock rls | 32/124 (25.8%) | 127/245 | 175/237 | 17/55 | — | — | 4/4 | 77/170 | — | 201/545 | 180.750 / 697.750 |
| Radarr movie | Arr cascade | 51/124 (41.1%) | 215/245 | 207/237 | 28/55 | — | — | 4/4 | 140/170 | — | 369/545 | 59.125 / 159.292 |
| Radarr movie | rls hybrid | 56/124 (45.2%) | 127/245 | 175/237 | 17/55 | — | — | 4/4 | 77/170 | — | 225/545 | 214.625 / 569.375 |
| Radarr movie | Runtime movie (historical) | 111/124 (89.5%) | 216/245 | 204/237 | 28/55 | — | — | 4/4 | 131/170 | — | 426/545 | 63.500 / 163.417 |
| Radarr movie | Runtime movie (parity) | 112/124 (90.3%) | 223/245 | 210/237 | 28/55 | — | — | 4/4 | 141/170 | — | 443/545 | 71.417 / 205.333 |
| Radarr movie | Runtime movie (E1.1, 2026-12-23) | 124/124 (100.0%) | 245/245 | 237/237 | 55/55 | — | — | 4/4 | 170/170 | — | 545/545 | see [E1.1](#e11-radarr-projection-status) |

The historical runtime rows come from separate local runs on the same machine
and Go version. The parity rows were measured on 2026-12-15 using Go 1.27.4
on darwin/arm64 with `GOMAXPROCS=1`. The Radarr input hash is identical
across runs. The parity synthetic run includes ten new authored cases.
Both parity runs recorded zero parse errors, invalid observations and
expected differences. Synthetic obfuscation remained 2/2 and Radarr hardcoded
subtitles remained 4/4.

Re-running the Radarr projection with main's runtime at `453a184` reproduced
the historical counts. The parity runtime meets or exceeds the frozen
cascade on every measured Radarr attribute and preserved every matching
assertion from main. **OPN-019 stayed open** at that point: the measurement
covered the pinned projection and left the omitted Arr rows and assertions and
Dictionarry agreement unresolved. The omitted rows became reviewed exceptions
on 2026-12-25 ([E1.1 closure](#e11-closure-2026-12-25)).

`go test -bench` on the historical 34 synthetic cases measured a median of **59.2 µs**
across five reported p50 values (56.9–61.3 µs). Each iteration called the typed
runtime parser and cycled through the corpus. Mean iteration times ranged from
56.6 to 67.0 µs, with 70 allocations per iteration. The evaluator table includes
the additional projection to corpus axes.

[Machine-readable results](arr-results.json) include hash, hardcoded subtitle
and obfuscation counts, the exact input hashes, and per-implementation
unsupported counts by axis and reason. `axis_not_implemented` means the adapter
omits the axis entirely. `no_projectable_observation` means the adapter did
not supply a value for a row on an axis it can otherwise emit. In Sonarr,
stock rls has 516 unsupported absolute-number and 516 unsupported full-season
observations, including empty/false assertions. The cascade and hybrid each
left 157 unsupported on those axes. All three left four Radarr hardcoded
subtitle assertions unsupported. The cascade lost to stock on Sonarr hashes
(29/36 vs. 35/36).

| Export coverage | Sonarr TV | Radarr movie |
| --- | ---: | ---: |
| Inline rows discovered | 1,608 | 1,034 |
| Emitted | 996 (61.9%) | 545 (52.7%) |
| Skipped | 612 | 489 |
| Generator declarations omitted | 3 | 2 |
| Partial revision assertions omitted | 309 | 286 |
| Membership-only language assertions omitted | 153 | 40 |

This table records the D8 spike export. Since 2026-12-23 the Radarr export
emits 580 rows and projects its partial revision assertions (see
[Revision coverage](#revision-coverage-2026-12-23)). Since 2026-12-24 both
exports project the membership-only language assertions as
`language_contains` (see
[Language containment coverage](#language-containment-coverage-2026-12-24)).

The Arr totals cover the projection, with overlapping omitted-assertion
reasons recorded for all discovered rows. The exporter audit has the per-file
inventory, license basis and the full skip and omission counts. The pinned
Arr tests contribute zero codec, HDR and complete revision assertions.
Synthetic results only measure agreement with Bonnyread's versioned examples
on those axes. The pinned Dictionarry dataset has **zero custom-format
reference assertions** after SQL replay, so CF agreement remains unmeasured
for all three candidates. [Arr extraction audit](arr-audit.md) ·
[Dictionarry audit](dictionarry-audit.md)

## E1.1 Radarr projection status

Measured on 2026-12-23 at the branch head on linux/amd64, Go 1.27.1,
`GOMAXPROCS=1`, against `radarr-movie.json` with SHA-256
`c63c45603f0148862a0a8c53f25937f614eed10d4088876ac501d5fbad5404dd`
(the CI fetch lane's pinned export):

| Field | Before (main `d10f737`) | After |
| --- | ---: | ---: |
| structure | 112/124 | 124/124 |
| attributes.source | 223/245 | 245/245 |
| attributes.resolution | 210/237 | 237/237 |
| attributes.modifier | 28/55 | 55/55 |
| attributes.group | 141/170 | 170/170 |
| attributes.language | 4/4 | 4/4 |
| attributes.hardcoded_subs | 4/4 | 4/4 |
| combined | 443/545 | 545/545 |

There were zero parse errors, invalid observations and expected differences.
No reviewed exception is claimed. [floors.json](floors.json) now requires
every projected assertion and lists no known failures. The synthetic movie
corpus stays at 46/46.

The changes in `internal/domain/releaseparser/arr/movie`:

- **Quality.** `quality.go` ports Radarr's `QualityParser.ParseQuality`
  decision tree at the pin, including the extension fallback and
  `QualityFinder`. It runs on the whole title, as Radarr does, not only on the
  metadata suffix. Radarr's `BRDISKRegex` nests unbounded lookaheads and
  timed out on the 4 KiB fuzz seeds, so `isBRDisk` evaluates the same predicate
  as a fixed sequence of linear scans. `TestBRDiskMatchesRadarrExpression`
  compares the two on 20,000 generated names. A local run over 200,000 names
  plus every title in both pinned Arr corpora found no difference.
- **Release groups.** The exact and bracket exception lists now match Radarr's
  `ReleaseGroupParser` at the pin. Exact exceptions are returned as written,
  including the numeric `126811`.
- **Titles.** Single-letter acronyms and `Dr.` keep their dots
  (`ParseMovieMatchCollection`). Underscores now read as spaces, so they never
  form acronyms.
- **Years.** After a German or TrueFrench tracker tag, the first later year
  counts, as in Radarr's tracker rule. A yearless name may take a year after
  its first technical tag.
- **Hashed anime titles.** The title runs to the last opening bracket before
  the hash, so parentheses inside the title survive.

Deliberate differences from Radarr. No pinned Radarr row exercises any of them:

| Behavior | Radarr | Bonnyread | Reason |
| --- | --- | --- | --- |
| Group name supplies the quality (`…1080p.x264-WEBDL`) | WEBDL-1080p | HDTV-1080p (group masked) | A group name is not a source claim (`TestFixtureProfileEquivalence`) |
| Bare codec, no source or resolution (`…2021.x264-Grp`) | SDTV | Unknown | A codec says nothing about the source (`TestDeriveFromParsedTitles`) |
| Year inside the trailing dash group | Title absorbs the group, year accepted | Ignored | A year in the group must not identify the movie |
| `Koten Gars` written with a space | Not an exception | `Koten_Gars` | Separator normalization happens before group matching |
| `Fight-BB`, `KCRT` | Not exceptions in Radarr | Exceptions | Kept from the earlier Sonarr-derived list |

Latency on the same host, two evaluator runs each: main `d10f737` p50
198–201 µs, p99 567–705 µs. This branch p50 317–363 µs, p99 739–741 µs. The extra
cost is the whole-title quality pass and the BR-DISK scans.

### Revision coverage (2026-12-23)

The exporter now projects Radarr's revision assertions as partial revision
objects. Each asserted field (`version`, `real`, `is_repack`) is compared on
its own and unasserted fields are never filled in. The pinned helper's
`proper` argument asserts version 2 or 1. This covers all 286 partial revision
assertions the exporter used to drop and emits 35 more rows (the anime version
and revision-regex fixtures and the repack table). Sonarr revisions were
projected the same way later the same day; see
[sonarr-evaluation.md](sonarr-evaluation.md#revision-coverage-2026-12-23).

Measured on darwin/arm64, Go 1.27.5, `GOMAXPROCS=1`, with the CI command
on a fresh pinned export. `radarr-movie.json` SHA-256
`742bf85f328e63a73978acbafe0878c2e7d4ce8acfaa3505a5ad414f52f30cd9`:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 124/124 | 124/124 |
| attributes.revision | 256/280 | 280/280 |
| other attributes | at totals | at totals |
| combined | 556/580 | 580/580 |

The runtime fix reads the revision as Radarr's `ParseQualityModifiers` does
and, like Radarr, from the whole name rather than the metadata suffix. It
keeps one deliberate difference. When a year anchors the movie title, the
revision is read from the year onward, so a title word such as "Proper" is not
a PROPER tag. Radarr would read it. Without a year the whole name is used, as
in Radarr. Radarr's version rule also needs a digit or `[` before an anime
`v2`, so a bare ` v2 ` no longer counts. Every earlier floor field is still
at its total and `known_failures` stays empty.

### Language containment coverage (2026-12-24)

Most upstream language rows assert only that a language is among the parsed
ones (`Contain` with no count, exact set, `First()` or `Single()`). The
exporter used to drop them as `contains-only`. It now projects a language
axis asserted only through `Contain` as the new attribute axis
`language_contains`: a non-empty set of ISO 639-1 codes (or `Unknown`) that
must all appear in the parser's observed `language` set. Other observed
languages are allowed and nothing is filled in. A `Contain` mixed with any
exact, count or position constraint keeps the earlier exact rules. A member
without an ISO 639-1 code still poisons the axis. The evaluator scores
`language_contains` against the observed `language` axis; adapters never
emit it.

This projects all 40 Radarr and all 153 Sonarr `contains-only` assertions,
into 40 and 148 new rows. No existing case changed, no row was removed, and
`arr-provenance.json` is unchanged (`ca48afa2…`). Measured on linux/amd64,
Go 1.27.1, `GOMAXPROCS=1`, with the CI command on a fresh pinned export.
`radarr-movie.json` SHA-256
`1c97572a3fd661814c1ce27ad6941d934e22250b19a8bb3a6144fa094fb56c56`:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| attributes.language_contains | 9/40 | 40/40 |
| other axes | at totals | at totals |
| combined | 589/620 | 620/620 |

The 31 misses were languages the movie rules did not recognise. The movie
language rule now also reads the pinned Radarr `LanguageParser` names
Persian, Bengali, Malayalam, Kannada, Albanian, Afrikaans, Marathi and
Tagalog, and its tags `tel` (Telugu), `lat`/`lav`/`lv` (Latvian), `urdu`,
`romansh`/`rumantsch`/`romansch`, `mongolian`/`khalkha` and
`georgian`/`geo`/`ka`/`kat`. They stay word-bounded like the existing movie
rules, whereas Radarr matches the names as substrings. Over every title in
both pinned exports, the only other change in movie language output is one
Radarr ParserFixture case with no language assertion, which now reports
Malayalam from the name it carries. `TestParseMovieRadarrLanguages` covers
the tokens on original titles. A deliberate mutation (dropping the Georgian
tokens) failed the floor at 36/40 with the four case IDs logged.

### Rejection coverage (2026-12-24)

Upstream rejection tests assert that the whole parse returns nothing
(`ParseMovieTitle(title).Should().BeNull()`). The exporter used to count
them as `rejection-or-whole-result` and drop the rows. It now projects
them as the boolean structure axis `rejected`, shared by both corpus
kinds: `true` for a null result and `false` for a direct
`ParseTitle(title).Should().NotBeNull()` (two Sonarr rows). A rejection
beside any other assertion on the same input is dropped as contradictory.
A `result.Should().NotBeNull()` on a bound local stays neutral, so no
earlier case changes. See the [audit](arr-audit.md) for the exact rules.

This adds 23 Radarr rows (all in `CrapParserFixture.cs`) and 33 Sonarr rows
(28 in `CrapParserFixture.cs`, 3 in `SeasonTitleParserFixture.cs` and 2 in
`DailyEpisodeParserFixture.cs`). The 620 Radarr and 1187 Sonarr cases
already exported are byte-identical. `arr-provenance.json` gains the three
newly emitting test files as sources (SHA-256 `88c89830…`), still without
fixture rows. Measured on linux/amd64, Go 1.27.1, `GOMAXPROCS=1`, with the
CI command on a fresh pinned export. `radarr-movie.json` SHA-256
`5652755891193a9918bacd014225843427905ce445c7b3195fcb9262c830758b`:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 124/147 (23 `rejected` unobserved) | 147/147 |
| implied.accepted | — | 148/148 |
| other axes | at totals | at totals |
| combined | 620/643 | 643/643 |

`releaseparser.MovieFacts` now observes `rejected` from the new
`movie.Release.Rejected`. It is true when Radarr's `ParseMovieTitle` would
return null at the pin: the title fails its pre-parse validation (a
password yEnc post, no letter or digit, or a hashed name) or none of the
adapted Radarr title rules match. The year-first and attribute-only
fallbacks are Bonnyread's own, so they count as unmatched; a late year
after the technical tags matches, as Radarr's year rules do. The movie
parser still fills the other fields of a rejected title, so the yearless
synthetic movie cases and production callers are unchanged.
`releaseparser.TVFacts` observes `rejected` as `tv.ErrNotParsed`, the
existing port of Sonarr's null `ParseTitle`; no TV parser change was
needed.

`rejected: true` alone cannot catch a parser that rejects too much, and the
pinned Radarr rows have no `rejected: false` assertion. Both floors
therefore score `implied.accepted`: every case that reads a property of a
context parse (it carries the `search_kind` hint and no `rejected` axis)
implies upstream did not reject the title, so the parser must observe
`rejected: false`. The floor test derives this; the export does not carry
it, so earlier cases keep their shape. It covers 148 Radarr and 570 Sonarr
cases.

Deliberate mutations failed the floors with case IDs logged:

- Treating a late year as unmatched failed `implied.accepted` at 147/148.
  This was a real false rejection in the first draft.
- An always-rejecting movie parser failed it at 0/148.
- A TV parser that never rejects failed structure at 526/557.
- A TV parser that always rejects failed structure at 555/557 and
  `implied.accepted` at 0/570.

Dropping only the password yEnc check did not fail. The one such pinned
title is yearless, so it is rejected anyway.

### Generator rows (2026-12-24)

The exporter now expands `TestCaseSource` generators (see the
[audit](arr-audit.md) for the exact shapes). It projects Radarr's "other
source" table: 14 rows, each formatted with four separators, giving 56
context-free quality cases with source, resolution, modifier where asserted,
and revision version 1. Radarr's 11 hashed-release rows assert
`ParseMoviePath`, which falls back to folder names. They are counted and
skipped as `path-entry-not-modelled`, because the corpus has no path entry.
The 643 earlier cases are byte-identical and in the same order, and
`arr-provenance.json` is unchanged.

The two failing cases were `SD-TV` and `HD-TV` with a dash, which upstream
reads as TV 480p and 720p. The movie runtime masked the release group before
reading the quality. Here the group parser reads `TV`, so the mask left `SD-`
and the source was lost. The runtime now masks a group only when that group
names a quality by itself, so `x264-WEBDL` still cannot supply WEB-DL.
`TestParseMovieQualityFollowsRadarr` covers both cases and fails without the
change. Measured on linux/amd64, Go 1.27.1, with the CI command on a fresh
pinned export. `radarr-movie.json` SHA-256
`36723473ba727c76b8a312ba85ed44d466aecf3a2165ae0c1b55adb828bfc45f`:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| attributes.source | 299/301 | 301/301 |
| attributes.resolution | 287/289 | 289/289 |
| attributes.modifier | 63/63 | 63/63 |
| attributes.revision | 336/336 | 336/336 |
| structure, implied.accepted, other axes | at totals | at totals |
| combined | 697/699 | 699/699 |

### Path entries (2026-12-24)

The corpus format gains the hint `entry: path`: the case title is a file
path, parsed with folder fallbacks. `movie.ParsePath` follows Radarr's
`ParseMoviePath`. It parses the file name in folder mode first, where a
year-first name is a match. While the result is rejected it parses the
directory and file names joined by a space, and then the directory name with
the file's extension. Both `/` and `\` separate components, as .NET reads an
OS-agnostic test path on Windows. A path without a parent directory has no
fallback, where .NET would resolve it against the working directory.
`MovieFacts` dispatches on the hint. The exporter projects Radarr's 11
hashed-release generator rows. Each asserts title, whole quality (source,
resolution, modifier, through the pinned Radarr `Quality.cs`) and group, and
none needs an exception. All 643 inline and 56 earlier generator cases are
byte-identical and in the same order. `arr-provenance.json` gains the
`radarr-hashedreleasefixture` source.

One runtime difference had to be bridged. Radarr reads the group as the last
`-group` followed by a word boundary anywhere in the name, and strips repost
tags only at the very end. The runtime's group rule is anchored at the end of
the name, so in the joined fallback the hashed file stem hid the directory's
group. For that fallback the group is read from the directory name alone,
with a trailing repost tag kept (`-NZBGeek` is the group there, as in
Radarr). A dash group inside the file stem is therefore not read.
`TestParsePath` and `TestMovieFactsPathEntry` cover the fallbacks with
synthetic paths.

Measured on linux/amd64, Go 1.27.1, with the CI command on a fresh pinned
export. `radarr-movie.json` SHA-256
`a8b6fa7dab95dcc9cae5a9ef1b56a14d8651f698916fa928686f0aa4de0215d5`. "Main
runtime" is `origin/main` (`2d945ed`) with only the corpus loader taught the
hint, so it parses each path as a release title:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 147/158 | 158/158 |
| attributes.group | 173/181 | 181/181 |
| attributes.source | 312/312 | 312/312 |
| attributes.resolution | 300/300 | 300/300 |
| attributes.modifier | 74/74 | 74/74 |
| implied.accepted | 159/159 | 159/159 |
| other axes | at totals | at totals |
| combined | 699/710 | 710/710 |

The floor minimums equal the totals and there are no known failures.

### Folder entries (2026-12-24)

The corpus format gains the hint `entry: folder` for movie corpora: the case
title is a folder name, parsed in folder mode as Radarr's
`ParseMovieTitle(title, true)` does. `movie.ParseFolder` exposes the folder
mode that `ParsePath` already used for the file name, where a year-first name
is a match; otherwise it parses like `Parse`. `MovieFacts` dispatches on the
hint, and the frozen D8 candidates leave folder cases unsupported. The
exporter reads `ParseMovieTitle(x, true)` with a literal `true` flag as a
folder entry. Of Radarr's 114 folder-mode rows, 109 are emitted: 99
`language_contains`, 7 exact `language`, 1 title and 2 IMDb id axes. The
other 5 name only PortugueseBR or Flemish, which have no ISO 639-1 code, and
are counted as `no-projectable-assertion`. All 710 earlier cases are
byte-identical and in the same order, the Sonarr corpus is unchanged, and
`arr-provenance.json` is unchanged.

No emitted folder row has a year-first name. Scoring the folder cases with
`Parse` in place of `ParseFolder` gives the same result, so the corpus does
not exercise the folder-only rule; `TestParseFolder` and
`TestMovieFactsFolderEntry` cover it with synthetic names. The failures were
gaps the folder rows exposed in rules shared with title parsing:

- **Languages.** The runtime gains the pinned `LanguageParser` tags it
  lacked: RoDubbed, HebDubbed, PLDUB, DUBPL, PLLEK and LEKPL, the Catalan
  spellings catala, catalán and català, VIE, KOR, a counted Ukrainian track
  (`2xUkr`), and the case-sensitive EN and ES (not after `DTS`). The tags stay
  word-bounded, so `3xUkrainian` is not a counted track, where Radarr's
  unbounded `UKR` would match it.
- **Group.** As in Radarr's `ReleaseGroupParser`, a language tag with a second
  part (`-Eng-2`) is not a group, so its language is still read.
- **Structure.** A year that opens a bracket of metadata (`[1987, BDRip]`) ends
  the title when no other rule matched, as Radarr's normal year rule allows. A
  digit after the year's separator still blocks it.

`TestParseMovieRadarrLanguages` and `TestParseMovieOpenBracketYear` cover these
rules with synthetic titles. Measured on linux/amd64, Go 1.27.1, with the CI
command on a fresh pinned export. `radarr-movie.json` SHA-256
`8bd6bfb2f07dabf8560e7f3f80d408d730e67e02d73bef584f819d699cc8c950`. "Main
runtime" is `origin/main` (`4c0fed7`) with only the corpus loader taught the
hint:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 161/161 | 161/161 |
| attributes.language | 11/11 | 11/11 |
| attributes.language_contains | 119/139 | 139/139 |
| implied.accepted | 264/268 | 268/268 |
| other axes | at totals | at totals |
| combined | 799/819 | 819/819 |

The floor minimums equal the totals and there are no known failures. The
Sonarr floor stays at 1343/1343.

### Alternate titles (2026-12-24)

The exporter reads Radarr's ordered title check: `MovieTitles.Count` equal to
the expected array's length, followed by a `for` loop from 0 in steps of 1
comparing each `MovieTitles[i]` with the expected element. Radarr builds
`MovieTitles` as the cleaned name followed by the parts it splits at `AKA`
or ` / `, so the projection maps the first part to `title` and the other
parts, in order, to `alternate_titles`, the vocabulary the synthetic corpus
already uses for AKA names. A name without a separator is a list of one and
maps to that title and `[]` (see the [audit](arr-audit.md#method)). All 12
such rows are folder entries; 9 carry an alternate title, including the
bracketed `(aka …)` and slash forms. All 819 earlier cases are byte-identical
and in the same order, and `arr-provenance.json` is unchanged.

The runtime already splits titles this way, so no parser change was needed.
Measured on darwin/arm64, Go 1.27.5, with the floor test on a fresh pinned
export. `radarr-movie.json` SHA-256
`ddfe169d099072c8bd12fe54fd4086f44d89c4886e5ec289fdbab9f81fae44b6`; "Main
runtime" is `origin/main` (`aa2f42a`), which this change does not alter:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 173/173 | 173/173 |
| implied.accepted | 280/280 | 280/280 |
| other axes | at totals | at totals |
| combined | 831/831 | 831/831 |

The floor minimums equal the totals and there are no known failures. The
Sonarr floor rises to 1374/1374 in the same change; see
[sonarr-evaluation.md](sonarr-evaluation.md#absolute-ranges-and-exact-language-arrays-2026-12-24).

### E1.1 closure (2026-12-25)

The exporter emits 764 of the 1,034 inline Radarr rows it finds, plus 67 cases
from all 25 generator rows. Since 2026-12-25 every one of the 270 skipped rows
and every recognised assertion left unprojected is a reviewed exception with
its upstream path and line in [arr-exceptions.json](arr-exceptions.json),
grouped into classes with a disposition and rationale (see
[arr-audit.md](arr-audit.md#reviewed-exceptions-2026-12-25)). The Radarr rows
are ISO code lookups (43), slugs (75), title normalisation (39), cleaned-title
comparisons (15), subtitle file names (36), quality detection sources (22),
scene checks (12), Original (5) and regional languages (11), unaxed
properties (10) and random input (2). None is a release-name assertion the
corpus could hold without a new axis, a new vocabulary or a ported Arr helper.
`TestRadarrRuntimeFloor` fails on a skipped row without an exception and on a
stale exception. The Sonarr corpus gained 73 cases (1447/1447) and its 253
remaining skips are reviewed the same way; see
[sonarr-evaluation.md](sonarr-evaluation.md#input-rewrites-title-info-years-and-reviewed-exceptions-2026-12-25).

The emitted rows assert no codec or HDR; those axes are measured only against
the synthetic corpora ([attribute-agreement.md](attribute-agreement.md)).
Dictionarry agreement and the RDM-020 fixture review are unchanged.

## Regex coverage

The inventory counts named cascade declarations used by each candidate,
including the four frozen acquisition expressions. Each expression is tested
with Go `regexp.Compile` unchanged, with case-insensitivity passed as an
equivalent inline option where enabled. This is a compile check. For
instance, RE2 and regexp2 differ in Unicode word boundaries, so compile
success alone does not establish matching equivalence. The timing run
executes the entire cascade inventory on regexp2. Both rls candidates use
the fork's Go `regexp` path. The fork's internal expanded pattern count is
outside this inventory.

| Candidate | Cascade rules | Compile in RE2 unchanged | Require regexp2 syntax |
| --- | ---: | ---: | ---: |
| Stock rls | 0 | — | — |
| Arr cascade | 40 | 24 (60.0%) | 16 (40.0%) |
| rls hybrid | 14 | 6 (42.9%) | 8 (57.1%) |

| Rule | Features unavailable in RE2 | Hybrid uses rule |
| --- | --- | --- |
| `acquisition.structure` | Negative lookahead | Yes |
| `acquisition.resolutions` | Negative lookbehind, negative lookahead | |
| `preprocess.tracker_prefix` | Positive lookahead | Yes |
| `structure.tv_episode`, `structure.tv_x_episode`, `structure.tv_season` | Negative lookbehind, negative lookahead | Yes |
| `structure.tv_daily` | Negative lookbehind, negative lookahead, named backreference to date separator | Yes |
| `structure.tv_absolute` | Positive lookahead | Yes |
| `quality.source`, `language.name_or_tag` | Negative lookahead | |
| `quality.anime_bluray`, `group.exceptions_bracket` | Positive lookbehind, positive lookahead | |
| `quality.brdisk` | Negative lookahead, positive lookahead | |
| `language.uppercase_tag` | Negative lookbehind, negative lookahead | |
| `group.anime` | Negative lookahead, negative lookbehind | Yes |
| `group.dash_or_bracket` | Negative lookahead, negative lookbehind, named backreference to group suffix | |

## Reproduce

From the Bonnyread root in fish, populate disposable local copies of the exact
upstream pins or set the two source paths to existing clones with those commits.
The exporter reads git objects at the pins in either case.

```fish
set eval_run (mktemp -d /tmp/bonnyread-parser-eval.XXXXXX)
set sonarr_src "$eval_run/Sonarr"
set radarr_src "$eval_run/Radarr"
git init -q "$sonarr_src"
git init -q "$radarr_src"
git -C "$sonarr_src" fetch -q --depth 1 https://github.com/Sonarr/Sonarr.git a8a82905e7cebad06a8414d84124cd13899abb89
git -C "$radarr_src" fetch -q --depth 1 https://github.com/Radarr/Radarr.git c90668a520664ad0c91812cfee57c41928ad2148

for trial in first second
    python3 -I -B internal/domain/releaseparser/arr_export.py \
        --sonarr "$sonarr_src" --radarr "$radarr_src" --out "$eval_run/$trial" \
        --check-provenance testdata/release-parser/arr-provenance.json
end
diff -qr "$eval_run/first" "$eval_run/second"

python3 -I -B -m unittest discover -s internal/domain/releaseparser/eval -p arr_export_test.py
go test ./...
go vet ./...
./scripts/check
cd internal/domain/releaseparser/eval
go test ./...
go vet ./...
GOMAXPROCS=1 go run . \
    -provenance ../../../../testdata/release-parser/arr-provenance.json \
    -files "$eval_run/first/sonarr-tv.json,$eval_run/first/radarr-movie.json" \
    > "$eval_run/arr-comparison.json"
```

The first and second exports matched byte for byte. Keep exported corpora and
any `-details` output in the disposable directory. Compare reproduced
agreement and engine inventory against the committed PR #6 Arr aggregates
with jq. Timing samples vary by run. The synthetic corpus has gained cases
since PR #6. The current evaluator runs the D8 candidates on TV corpora only,
so compare the Sonarr aggregates here:

```fish
jq '{engines, corpora} |
    .engines |= map(select(.implementation != "runtime-movie")) |
    .corpora |= map(select(.id == "sonarr-parsertests")) |
    del(.corpora[].implementations[].p50_ns, .corpora[].implementations[].p99_ns)' \
    "$eval_run/arr-comparison.json" > "$eval_run/reproduced.json"
jq '{engines, corpora} |
    .corpora |= map(select(.id == "sonarr-parsertests")) |
    del(.corpora[].implementations[].p50_ns, .corpora[].implementations[].p99_ns)' \
    ../../../../testdata/release-parser/arr-results.json > "$eval_run/recorded.json"
diff -u "$eval_run/recorded.json" "$eval_run/reproduced.json"
```

To reproduce the frozen D8 movie rows, run the historical evaluator from a
disposable extract of `d8d47d09a6bbb042828b96645ee4413b0e2ec3d5`. Start
from the Bonnyread root:

```fish
mkdir "$eval_run/d8"
git archive d8d47d09a6bbb042828b96645ee4413b0e2ec3d5 | tar -x -C "$eval_run/d8"
set bonnyread_root (pwd)
cd "$eval_run/d8/internal/domain/releaseparser/eval"
GOMAXPROCS=1 go run . \
    -provenance ../../../../testdata/release-parser/arr-provenance.json \
    -files "$eval_run/first/sonarr-tv.json,$eval_run/first/radarr-movie.json" \
    > "$eval_run/arr-comparison-d8.json"
jq '{engines, corpora} |
    .engines |= map(select(.implementation != "runtime-movie")) |
    .corpora[].implementations |= map(select(.name != "runtime-movie")) |
    del(.corpora[].implementations[].p50_ns, .corpora[].implementations[].p99_ns)' \
    "$eval_run/arr-comparison-d8.json" > "$eval_run/reproduced-d8.json"
jq '{engines, corpora} |
    .corpora |= map(select(.id == "sonarr-parsertests" or .id == "radarr-parsertests")) |
    del(.corpora[].implementations[].p50_ns, .corpora[].implementations[].p99_ns)' \
    "$bonnyread_root/testdata/release-parser/arr-results.json" > "$eval_run/recorded-d8.json"
diff -u "$eval_run/recorded-d8.json" "$eval_run/reproduced-d8.json"
cd "$bonnyread_root"
```

On 2026-12-15 both diffs were empty against the same local export.

To reproduce the parity rows, run from `internal/domain/releaseparser/eval` with
the export already present in `$eval_run/first`:

```fish
GOMAXPROCS=1 go run . > "$eval_run/synthetic.json"
GOMAXPROCS=1 go run . \
    -provenance ../../../../testdata/release-parser/arr-provenance.json \
    -files "$eval_run/first/radarr-movie.json" > "$eval_run/radarr-parity.json"
jq '.corpora[] | .id as $id | .implementations[] |
    select(.name == "runtime-movie") | {corpus: $id} + .' \
    "$eval_run/synthetic.json" "$eval_run/radarr-parity.json"
```

From the repository root, run the standalone parser benchmark and fuzz target:

```fish
GOMAXPROCS=1 go test ./internal/domain/releaseparser/arr/movie -run='^$' \
    -bench=BenchmarkMovieSyntheticCorpus -benchmem -count=5 -cpu=1
go test ./internal/domain/releaseparser/arr/movie -run='^$' \
    -fuzz=FuzzMovieParse -fuzztime=30s -parallel=2
```

## Local Radarr floor

Run the floor from `internal/domain/releaseparser/eval` using an existing export
directory. The test prints a skip message when the environment variable is
unset. If set, it verifies the SHA-256 hashes of `radarr-movie.json` and the
checked-in Arr provenance before scoring.

```fish
BONNYREAD_RADARR_EXPORT="$eval_run/first" GOMAXPROCS=1 \
    go test -count=1 -run '^TestRadarrRuntimeFloor$' -v .
```

[floors.json](floors.json) records the minimum matches and exact denominators
for the measured attributes, structure and combined scores. It also lists
known mismatches by assertion field and stable case ID. An additional mismatch
on any field fails the test even if a different case improves. A new parse
error, unsupported observation, or invalid observation also fails. To raise
a floor, review the new counts and remove the resolved mismatch IDs using
the evaluator's `-details` output in a private disposable directory. Since
2026-12-23 every minimum equals its total and the known-mismatch list is
empty, so any mismatch fails.

## Match timeout under the race detector

Each runtime rule has a 250 ms regexp2 match timeout. `./scripts/check`
runs the `FuzzMovieParse` seeds under `go test -race`. Under concurrent load,
long separator-heavy seeds sometimes failed with `ErrMatchTimeout`. The
largest single match came from the end-anchored `dashGroup` release-group
rule on the repost seed (`Title.2024.1080p.WEB-DL.x264`, then `-RP` 1,300
times, then `-OTHER`). A forward scan retries the group and its lookbehind at
every dash. The group holds at most one dash and must reach the end of the
input, so a match can start only at one of the last two dashes. The parser
now starts the same expression at the second-to-last dash. The lookbehind still
sees the whole input. `FuzzDashGroupStart` and `TestDashGroupStartMatchesFullScan`
compare the result with the full scan.

| `dashGroup` on the repost seed | Before (full scan) | After |
| --- | ---: | ---: |
| `go test -bench`, 5 runs | 2.57–2.75 ms | 1.06–1.08 µs |
| `go test -race -bench -benchtime=10x`, 3 runs | 77.0–80.7 ms | 29.3–30.6 µs |
| Worst single match inside `Parse` under `-race` (3 probe runs before, 2 after) | 79.6–305.1 ms | 42.8–44.7 µs |
| Whole `Parse` under `-race` | 222–252 ms | 149–151 ms |

The remaining heavy rules (`qualitySource`, `languageName`, `edition` and
`trackerLanguage`) are already linear. Radarr's BR-DISK expression is not
linear. It timed out on four 4 KiB seeds even without the race detector, so the
parser evaluates it as linear scans (`isBRDisk`, see
[E1.1](#e11-radarr-projection-status)). `TestBRDiskStaysLinear` covers those seeds. Each needs about 3 ms on a 4 KiB seed
without the race detector and about 30 times as long with it. On the
committed seeds, probe runs measured up to 108 ms per match, with one 366 ms
outlier while other jobs shared the machine. An uncommitted probe of 4 KiB of
alternating letters and spaces reached 200 ms in `trackerLanguage`. With 14 CPU-bound processes on the 10-core host, 10
runs of 3 race-enabled seed passes each had six seed failures before
the change (four seeds), three with only the `dashGroup` change (the `[[a`
and `.Extended.Cut` seeds), and none with the race-only budget below.
Race-instrumented builds therefore scale the match budget by 10
(`timeout_race.go`). Only `./scripts/check` builds with `-race`. Production
builds keep 250 ms, which `TestProductionMatchTimeout` asserts. Exponential
backtracking still exceeds the scaled budget. All measurements were taken on
2026-12-15 on the Apple M1 Pro host above with Go 1.27.4.

```fish
GOMAXPROCS=1 go test ./internal/domain/releaseparser/arr/movie -run='^$' \
    -bench=BenchmarkDashGroupRepostSeed -count=5 -cpu=1
GOMAXPROCS=1 go test -race ./internal/domain/releaseparser/arr/movie -run='^$' \
    -bench=BenchmarkDashGroupRepostSeed -count=3 -cpu=1 -benchtime=10x
go test ./internal/domain/releaseparser/arr/movie -run='^$' \
    -fuzz=FuzzDashGroupStart -fuzztime=90s -parallel=4
```

The probe and load runs used temporary instrumentation that is not
committed. Runtime parses of all 1,619 synthetic and local Arr titles and
the fuzz seeds were byte-identical before and after the change.

## CI scope

The required `./scripts/check` gate exercises the runtime against the
checked-in synthetic movie corpus. The optional Radarr floor uses local files.
CI does not fetch, store or publish Arr fixtures.
