# Sonarr TV parser floor (E1.1)

The runtime TV parser (`internal/domain/releaseparser/arr/tv`, projected by
`releaseparser.TVFacts`) is scored against the pinned Sonarr `ParserTests`
export. Only aggregate counts and case IDs are recorded here (D24); the
export stays in a disposable directory.

## Run locally

From the repository root:

```sh
export_dir=$(./scripts/fetch-parser-corpora)
trap 'rm -rf -- "${export_dir%/*}"' EXIT
cd internal/domain/releaseparser/eval
BONNYREAD_SONARR_EXPORT="$export_dir" GOMAXPROCS=1 \
  go test -count=1 -run '^TestSonarrRuntimeFloor$' -v .
```

The test also reads `BONNYREAD_RADARR_EXPORT` when `BONNYREAD_SONARR_EXPORT`
is unset, because one export directory holds both corpora. Without either
it skips. The CI `parser-floor` job runs both runtime floors.

[sonarr-floors.json](sonarr-floors.json) pins the export
(`sonarr-tv.json` SHA-256 from `scripts/parser-corpora-manifest.json`)
and its counts. The `arr-provenance.json` digest is shared with the Radarr
floor and lives only in [floors.json](floors.json).

## Results at the Sonarr pin (2026-12-23)

| Axis | Before (main 87fa3db) | After |
| --- | ---: | ---: |
| Structure | — | 524/524 |
| Source | — | 260/260 |
| Resolution | — | 260/260 |
| Modifier | — | 256/256 |
| Group | — | 204/204 |
| Hash | — | 36/36 |
| Language | — | 9/9 |
| Combined | — | 996/996 |

The 2026-12-23 revision projection below raises the combined total to
1039/1039, and the 2026-12-24 language containment projection to
1187/1187.

Before this change the production TV code had matchers only (single
episode, daily, coverage), which need the series title and target numbers
as input and cannot project a corpus row. The best earlier measurement
was the frozen D8 Arr cascade candidate in the evaluator: structure
178/524 and combined 579/996.

The parser is a regexp2 port of Sonarr's ordered `ReportTitleRegex`
cascade with `ParseMatchCollection`, plus Sonarr's `QualityParser`,
`ReleaseGroupParser` and `LanguageParser.ParseLanguages`. See
[the TV notice](../../internal/domain/releaseparser/arr/tv/NOTICE.arr.md). Codec,
HDR, hardcoded subtitles and obfuscation, which Sonarr does not parse,
come from the shared runtime movie attribute rules. All 35 synthetic TV
assertions in [tv.json](tv.json) also conform (`TestSyntheticTVCorpus`).

Every floor minimum equals its total and `known_failures` is empty, so
any mismatch is a regression. A deliberate mutation (SDTV at 576 lines)
failed the floor with 23 new resolution mismatches, logged by case ID.

## Revision coverage (2026-12-23)

The exporter now projects Sonarr's revision assertions the same way as
Radarr's: each asserted field (`version`, `real`, `is_repack`) becomes one
field of a partial revision object, unasserted fields are never filled in,
and the evaluator compares only the asserted fields. The pinned
`ParseAndVerifyQuality` helper's `proper` argument asserts version 2 or 1.
All 309 assertions the exporter used to drop as `partial-revision` are now
projected into 303 revision axes, and 43 more rows are emitted (the anime
version fixture, the revision-regex fixture and the repack and anime
version rows of the quality fixture). The 996 existing cases keep every
earlier axis unchanged; only the `revision` axis is added. The Radarr
export is byte-identical.

Measured on linux/amd64, Go 1.27.1, `GOMAXPROCS=1`, with the CI command
on a fresh pinned export. `sonarr-tv.json` SHA-256
`177b90ac9bf124c49332091fbb5d73c7b25c8c0867b76970341a22d14c0f5305`:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 524/524 | 524/524 |
| attributes.revision | 303/303 | 303/303 |
| other attributes | at totals | at totals |
| combined | 1039/1039 | 1039/1039 |

The runtime TV parser already reads revisions as Sonarr's `QualityParser`
does, so no parser change was needed. A deliberate mutation (every
revision reported as version 1) failed the floor at 261/303 with new
mismatches logged by case ID.

## Language containment coverage (2026-12-24)

The exporter now projects Sonarr's membership-only language assertions
(`Contain` with no count or exact set) as `language_contains`, the same way
as Radarr's; see
[evaluation.md](evaluation.md#language-containment-coverage-2026-12-24).
All 153 former `contains-only` assertions become 148 new rows; the 1039
existing cases are unchanged. The TV parser's port of Sonarr's
`LanguageParser.ParseLanguages` already matched every one, so no parser
change was needed.

Measured on linux/amd64, Go 1.27.1, `GOMAXPROCS=1`, with the CI command on
a fresh pinned export. `sonarr-tv.json` SHA-256
`5ce4fda8daad1628f217850e0ef39802f6cf5cd11bbe37b302d3116beaa7c493`:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| attributes.language_contains | 148/148 | 148/148 |
| other axes | at totals | at totals |
| combined | 1187/1187 | 1187/1187 |

## Rejection coverage (2026-12-24)

The exporter now projects Sonarr's whole-result null checks as the
`rejected` structure axis; see
[evaluation.md](evaluation.md#rejection-coverage-2026-12-24). The 31
`ParseTitle(title).Should().BeNull()` rows assert `true`, and the two
direct `Should().NotBeNull()` rows assert `false`. That adds 33 rows: 28
in `CrapParserFixture.cs`, 3 in `SeasonTitleParserFixture.cs` and 2 in
`DailyEpisodeParserFixture.cs` (the ambiguous-date rows, not the
wall-clock tests). The 1187 earlier cases are unchanged. `TVFacts`
observes `rejected` as `tv.ErrNotParsed`, and the TV parser already
rejected and accepted every one, so no parser change was needed. The
floor also scores `implied.accepted`: the 570 cases that read a property
of `ParseTitle` must not be observed as rejected.

Measured on linux/amd64, Go 1.27.1, `GOMAXPROCS=1`, with the CI command on
a fresh pinned export. `sonarr-tv.json` SHA-256
`5927cb9f388291bdc9934b34b48fe1402295951cdb64bd15bbcdf52974697122`:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 524/557 (33 `rejected` unobserved) | 557/557 |
| implied.accepted | — | 570/570 |
| other axes | at totals | at totals |
| combined | 1187/1220 | 1220/1220 |

A TV parser that never rejects failed structure at 526/557. One that
always rejects failed structure at 555/557 and `implied.accepted` at
0/570. Both runs logged the case IDs.

### Generator rows (2026-12-24)

The exporter now expands `TestCaseSource` generators (see the
[audit](arr-audit.md)). It projects two tables as context-free quality
cases:

- the own-quality-name table: 16 rows, each a title formatted with the
  pinned `Quality.cs` name and asserting the whole quality;
- the "other source" table: 14 rows, each formatted with four separators,
  giving 56 cases with quality and revision version 1.

The 20 hashed-release rows assert `ParsePath`, which falls back to folder
names. They are counted and skipped as `path-entry-not-modelled`. The 1220
earlier cases are byte-identical and in the same order. The TV runtime
matched all 72 new cases without a parser change. Measured on linux/amd64,
Go 1.27.1, with the CI command on a fresh pinned export. `sonarr-tv.json`
SHA-256 `a908c1e4e138926c97e69cae6d8b5940d5315bb3770a27081ed0ebffdb4b96d7`:

| Field | Before (1220-case export) | After |
| --- | ---: | ---: |
| attributes.source | 260/260 | 332/332 |
| attributes.resolution | 260/260 | 332/332 |
| attributes.modifier | 256/256 | 328/328 |
| attributes.revision | 303/303 | 359/359 |
| structure, implied.accepted, other axes | at totals | at totals |
| combined | 1220/1220 | 1292/1292 |

### Path entries (2026-12-24)

Cases with the hint `entry: path` are file paths. `tv.ParsePath` follows
Sonarr's `ParsePath`: the file name (after joining a space-separated `S02 01`)
is parsed first; a bare episode file in a season folder is read from both
names; a numbered file selects that episode of the directory's release; then
the directory and file names joined by a space, and the directory name with
the file's extension, are tried. Both `/` and `\` separate components. A path
without a parent directory has no fallback. `TVFacts` reads quality, group
and languages from the name the release was parsed from, as Sonarr does.

The exporter projects the 20 hashed-release generator rows (title, whole
quality, group) and 31 of the 33 `PathParserFixture` rows (season, episode,
empty absolute numbers, not a full season; `EpisodeNumbers[0]` is read as
`First()`). The 1292 earlier cases are byte-identical and in the same order.
`arr-provenance.json` gains the `sonarr-hashedreleasefixture` and
`sonarr-pathparserfixture` sources.

Three hashed-release rows use reversed file names. Sonarr turns a reversed
name around and then reads quality and group from the turned name, while
`TVFacts` read them from the input. `tv.Release.Name` now records the name
the structure was read from, and `TVFacts` reads attributes from it.
`TestTVFactsReversedNameAttributes` covers this with a synthetic name.

Measured on linux/amd64, Go 1.27.1, with the CI command on a fresh pinned
export. `sonarr-tv.json` SHA-256
`31a93eb8df6aeda051fdbd6e5ef7a3fdfdb70b0fe5f88b92cae62cfb1bc6f0f8`. "Main
runtime" is `origin/main` (`2d945ed`) with only the corpus loader taught the
hint, so it parses each path as a release title:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 579/608 | 608/608 |
| implied.accepted | 620/621 | 621/621 |
| attributes.group | 221/224 | 224/224 |
| attributes.source | 350/352 | 352/352 |
| attributes.resolution | 351/352 | 352/352 |
| attributes.modifier | 348/348 | 348/348 |
| other axes | at totals | at totals |
| combined | 1312/1343 | 1343/1343 |

The floor minimums equal the totals and there are no known failures.

## Absolute ranges and exact language arrays (2026-12-24)

The exporter evaluates `var x = Enumerable.Range(first, last - first + 1).ToArray()`
over integer arguments into the exact list it builds, and accepts a brace-free
array literal (`new[] { Language.Spanish, Language.Catalan }`) as the argument of
`BeEquivalentTo` or `Equal`. This projects 31 more rows: 21
`AbsoluteEpisodeNumberParserFixture` multi-episode rows (exact
`absolute_numbers`, title, full season), 9 `LanguageParserFixture` rows (exact
`language` sets) and 1 `UnicodeReleaseParserFixture` row without an input
rewrite. All 1343 earlier cases are byte-identical and in the same order, and
`arr-provenance.json` is unchanged.

The runtime already passes every new case, so no parser change was needed.
Measured on darwin/arm64, Go 1.27.5, with the floor test on a fresh pinned
export. `sonarr-tv.json` SHA-256
`36e76a9edcb5876655a25ffa1b458ede7ab1ce9c8470a55b61fd4cead8083366`; "Main
runtime" is `origin/main` (`aa2f42a`), which this change does not alter:

| Field | Main runtime on new export | After |
| --- | ---: | ---: |
| structure | 630/630 | 630/630 |
| implied.accepted | 643/643 | 643/643 |
| attributes.language | 18/18 | 18/18 |
| other axes | at totals | at totals |
| combined | 1374/1374 | 1374/1374 |

The floor minimums equal the totals and there are no known failures.

## Input rewrites, title-info years and reviewed exceptions (2026-12-25)

The exporter now models four more shapes (see
[arr-audit.md](arr-audit.md#method)):

- **`XmlCleaner.ReplaceUnicode`.** Sonarr's RSS reader applies this rewrite to
  every feed before parsing, and 48 `UnicodeReleaseParserFixture` rows apply
  it to their input. The exporter models it (drop every UTF-16 unit outside
  the XML 1.0 character ranges) only while the pinned `XmlCleaner.cs` has its
  audited SHA-256, which the fetch manifest also pins. The corpus input is the
  rewritten title, as Sonarr's parser sees it.
- **Property-path locals.** `var info = ParseTitle(x).SeriesTitleInfo` binds a
  plain property path of a context parse. `SeriesTitleInfo.Year` projects to
  the shared `year` axis (18 rows); `TitleWithoutYear` and `AllTitles` have no
  corpus axis and are counted as unprojected.
- **Unreadable arguments on unaxed properties.** A cast such as `(decimal)x`
  no longer skips a row when the property it asserts has no corpus axis
  (`SpecialAbsoluteEpisodeNumbers`, detection sources). The 3 anime recap rows
  now project their title, empty absolute numbers and full season.
- **Azerbaijani and Uzbek** map to `az` and `uz` (4 language rows).

That adds 73 rows and 73 cases. The 1374 earlier cases are byte-identical, and
`arr-provenance.json` is unchanged. The runtime passes every new case without a
parser change. Measured on linux/amd64, Go 1.27.1, with the CI floor tests on a
fresh pinned export, `sonarr-tv.json` SHA-256
`fcdf148f6c15bbbfd4287f09aae9e3b3b5ed90614ef8e017380f74b7cd8b4b4d`:

| Field | Before | After |
| --- | ---: | ---: |
| structure | 630/630 | 699/699 |
| implied.accepted | 643/643 | 716/716 |
| attributes.group | 224/224 | 271/271 |
| attributes.language | 18/18 | 22/22 |
| other axes | at totals | at totals |
| combined | 1374/1374 | 1447/1447 |

Every row the exporter still skips (253 of 1608) and every recognised
assertion it leaves unprojected now has a reviewed exception with its upstream
reference in [arr-exceptions.json](arr-exceptions.json). The floor test fails
on a skipped row without an exception and on an exception whose row is no
longer skipped.

## Limits

- The exporter projects 1355 of 1608 inline Sonarr rows and all 50
  generator rows (92 cases). The 253 skipped rows are reviewed exceptions
  (see [arr-audit.md](arr-audit.md#reviewed-exceptions-2026-12-25)): ISO code
  lookups, title normalisation and cleaned-title comparisons, subtitle file
  names, scene checks, quality detection sources, `ParseSeasonTitle`, the
  parsing service, wall-clock and random inputs, Original and regional
  languages, and three path shapes. Rejection tests built from loops, formatted
  inputs or the wall clock stay unmeasured by the corpus. Language rows that
  name Original or a regional language still poison the language axis (12
  assertions).
- Sonarr's check that drops a trailing quality bracket before matching
  uses a fixed token list instead of the full quality parser.
- Languages without an ISO 639-1 code fold to pt, es or nl, and
  Original is not reported.
- The future air date check uses the wall clock, as Sonarr does.
- Production evaluation (`internal/domain/evaluation`) still uses the TV
  matchers; wiring `tv.Parse` and `tv.ParsePath` into release evaluation
  and import is separate work.
- `ParsePath` never resolves a path without a parent directory against the
  working directory, as .NET does; such a path gets no folder fallback.
