# Arr parser-test projection audit

Audited on 2026-12-14. This record covers the pinned Sonarr and Radarr NUnit parser tests in
`src/NzbDrone.Core.Test/ParserTests`. It records which test rows
[`arr_export.py`](../../internal/domain/releaseparser/arr_export.py) can project into the corpus
format. The generated corpora contain upstream test inputs and expectations. They are
written outside the repository and are **not committed**. This file and
[`arr-provenance.json`](arr-provenance.json) contain no fixture rows and no parser regular
expressions. They contain only paths, object IDs, hashes, counts and reason labels.

Since 2026-12-25 every discovered row is either projected or a **reviewed exception**:
[`arr-exceptions.json`](arr-exceptions.json) lists each skipped row and each unprojected
assertion reason with its upstream reference, a class, a disposition and a rationale (see
[Reviewed exceptions](#reviewed-exceptions-2026-12-25)). The floor tests fail when the
private export and the register disagree. This is the EVL-006 expected-difference list for
the Phase 1 corpora (Sonarr and Radarr); the other forks' corpora come in their phases. The
CF agreement metric in EVL-016 cannot be computed, because the pinned Dictionarry database
has no `custom_format_tests`.

## License basis

| Source | Pin | Evidence (git blob, sha256 of raw bytes) | License claimed |
| --- | --- | --- | --- |
| Sonarr | `a8a82905e7cebad06a8414d84124cd13899abb89` | `COPYRIGHT.md` `c9c7745bb5aea5069d7205a5b8b2b6992af68e2a` (`3f2ea167…2693`) says "either version 3 of the License, or (at your option) any later version". `LICENSE.md` `2a99aeee332d088bae1804e66f78028bdc115013` (`8951bda6…0680456`) is the GPLv3 text. `README.md` `6484092c5f211387ad568339e8b9c472013484e4` links GNU GPL v3. | GPL-3.0-or-later |
| Radarr | `c90668a520664ad0c91812cfee57c41928ad2148` | `LICENSE` `9cecc1d4669ee8af2ca727a5d8cde10cd8b2d7cc` (`589ed823…de1bad2`) is the GPLv3 text. `README.md` `1131ce4e507cdb3237fff983016c1847d14e51c4` says "GNU GPL v3". No "or any later version" grant was found in any other tracked file (`git grep`). | GPL-3.0-only (conservative) |

None of the test files in either pinned `ParserTests` tree has a copyright or license
header, so the root notice governs them. Both licenses permit combination with
Bonnyread's AGPL-3.0 under GPLv3 §13 and AGPLv3 §13 (D5a). If the private corpora are
ever redistributed, they must carry the GPL notice and this attribution. Sonarr's CLA
(`CLA.md`) governs contributions to Sonarr, not downstream recipients. Full SHA-256 values
are in each source description in `arr-provenance.json`.

## Method

- **Pinned reads.** Sources are read only from git objects of the exact commit
  (`git rev-parse <pin>:<path>`, then `git cat-file blob`). Each object's SHA-1 is
  re-verified against its content, so dirty or untracked working-tree files cannot
  enter the output (tested). Hashes are taken over raw blob bytes. Parsing strips a BOM
  and converts CRLF to LF.
- **Rows.** Only direct inline `[TestCase(...)]` rows count as discovered rows. Arguments
  must be literals, `null`/booleans, `Enum.Member` or literal arrays. Rows with
  `Ignore`, `Explicit` or `ExpectedResult` are skipped. The invariant discovered =
  emitted + skipped is enforced per file.
- **Generator rows (2026-12-24).** Each `[TestCaseSource(nameof(X))]` or
  `[TestCaseSource("X")]` declaration is resolved to a `public static object[] X`
  field in the same file. Each `new object[] { ... }` element with literal arguments is
  one generator row, run through the same statement allowlist. Any other element is
  skipped as `unparsed-generator-row`, and an unresolved field as
  `unresolved-generator-source`. Three shapes are accepted in generator rows only, so
  inline rows are unaffected:
  - `var x = string.Format("<literal with one {0}>", <arg>)`, where the argument is
    `quality.Name`, the name literal of the pinned `Quality.cs` declaration (Sonarr), or
    `param.Replace(' ', c)`;
  - one `foreach (var c in new char[] { ... })` loop around the whole body, which
    expands the row into one case per character;
  - Sonarr's `result.Quality.Should().Be(quality)`, which projects the whole quality
    the way the fingerprinted helper does;
  - `result.Quality.Quality.Should().Be(quality)` on a context or path parse
    (2026-12-24), which projects the whole quality in the same way. Radarr's members are
    resolved through the pinned Radarr `Quality.cs` into source, resolution (0 becomes
    `null`) and modifier (`none` when omitted); `Unknown` asserts no source or
    resolution and no modifier.

  A row is emitted only if every case it expands to is emitted. Upstream's row passes
  only if every iteration passes. Case IDs are `<source>-l<row line>`, with `-i<n>` for
  loop iterations. Generator rows
  are counted apart from inline rows: generator rows = emitted rows + skipped rows,
  per file.
- **Path entries (2026-12-24).** `Parser.Parser.ParsePath(p)` (Sonarr) and
  `Parser.Parser.ParseMoviePath(p)` (Radarr) are context entries whose cases carry the
  hints `search_kind` and `entry: path`. The path must be OS-agnostic: a generator
  literal `"...".AsOsAgnostic()` or an inline `ParsePath(path.AsOsAgnostic())`.
  `AsOsAgnostic` is the identity on Windows, so the literal is kept as written, and the
  runtime reads both `/` and `\` as separators, as .NET does there. Any other path
  argument is skipped as `path-not-os-agnostic`. One input read through two entries
  (path, folder or title) is skipped as `mixed-entries`. Indexing a list with `[0]` is
  read as `First()`; any other index is `unsupported-accessor`.
- **Folder entries (2026-12-24).** Radarr's `Parser.Parser.ParseMovieTitle(x, true)`
  (`isDir` set) is a context entry whose cases carry the hints `search_kind` and
  `entry: folder`. Only a literal `true` flag on a bound string is recognised; any other
  flag argument is `unsupported-subject`. The runtime parses these cases with
  `movie.ParseFolder`, which also accepts a year-first name.
- **Range locals, array literals and ordered title loops (2026-12-24).** Three more
  shapes are accepted in inline and generator rows:
  - `var x = Enumerable.Range(start, count).ToArray()`, where `count` is one value or
    `last - first + n` over integer arguments and literals. The local is the exact list
    `start .. start + count - 1`. Before allocation, the exporter checks that the
    operands, intermediate arithmetic and final element fit in a signed 32-bit integer
    and that the count is at most 1,000. A violation skips the row as
    `range-out-of-bounds`. A negative count (which throws in .NET) or an unsupported
    count shape still skips the row as `unsupported-local`.
  - A brace-free array literal `new[] { a, b }` (or `new int[]`, `new string[]`,
    `new Language[]`) whose elements are arguments, literals or enum members. It is
    accepted only as the argument of `BeEquivalentTo` or `Equal` with no accessor, so it
    asserts an exact list or set. Anywhere else it is `unsupported-argument`, and any other
    brace still makes a `block-statement`. A cast element such as `(decimal)x` is
    `unsupported-argument`.
  - Radarr's ordered title check: `r.MovieTitles.Count.Should().Be(expected.Length)`
    immediately followed by `for (var i = 0; i < r.MovieTitles.Count; i += 1)` around
    the single statement `r.MovieTitles[i].Should().Be(expected[i])`. Together they assert
    the whole list in order. Without the count, or with another start or step, the loop
    stays a `block-statement`. Radarr builds `MovieTitles` as the cleaned name followed by
    the parts it splits at `AKA` or ` / ` (blank parts and parts equal to the name are
    dropped), so a list of one is a name without alternates. The projection maps the
    first part to `title` and the remaining parts, in order, to `alternate_titles`, the
    vocabulary of the synthetic corpus (`tidelock-aka-alternate-title`); a list of one
    maps to that `title` and `[]`. A list whose name reappears among its parts, or with
    repeated parts, is not a shape Radarr builds and is counted as
    `ambiguous-movie-titles` (draft vocabulary decision, open for review). Before
    projecting a multipart title, the exporter checks that the parts reproduce the
    entire cleaned name in order, with space-delimited `AKA` or slash separators.
    A parenthesized `(aka ...)` is allowed for the final part. A failed check counts
    the assertion as `undecomposed-movie-titles` and skips the row as
    `no-projectable-assertion` if no other assertion projects. Neither new reason
    occurs at the pins.
- **Input rewrite, property locals and unaxed arguments (2026-12-25).**
  - Sonarr's `x = XmlCleaner.ReplaceUnicode(x)` before any parse rebinds the input to the
    rewritten string: every UTF-16 unit outside the XML 1.0 character ranges (tab, LF,
    CR, U+0020..U+D7FF, U+E000..U+FFFD) is dropped, so a character beyond the Basic
    Multilingual Plane goes whole. It is the rewrite Sonarr's RSS reader applies to every
    feed. The model is applied only while the pinned `src/NzbDrone.Core/Indexers/XmlCleaner.cs`
    has its audited raw SHA-256 (`17d0e98c…8bf283`, also pinned in the fetch manifest);
    otherwise, or after a parse, the statement stays `unsupported-statement`.
  - `var x = <context entry>(p).A.B` binds a plain property path (no call, index or
    accessor) of a `ParseTitle`/`ParseMovieTitle`/path/folder parse; `x.C` then reads
    `A.B.C`. Sonarr's `SeriesTitleInfo.Year` projects to `year` (0 becomes `null`). A
    property tail on an attribute parser, or with a call, stays `unsupported-local`.
  - An argument the exporter cannot read (a cast, an enum without a mapping) no longer
    skips the row when the asserted property has no corpus axis; it is counted as
    `no-corpus-axis:<property>`. On a property with an axis it still skips the row.
  - Azerbaijani and Uzbek map to `az` and `uz`.
- **Skipped row IDs (2026-12-25).** The manifest lists every skipped inline row per file as
  `{id, method, reason}` (`skipped_row_ids`), with the case ID the row would have had.
- **Statements (fail closed).** Every statement in the method must match a fixed shape:
  - `var x = <entry>(<param>)` with no property tail, where the entry is `ParseTitle`, `ParseMovieTitle` with
    one argument, a path or folder entry (above), `QualityParser.ParseQuality`,
    `ReleaseGroupParser.ParseReleaseGroup` or `LanguageParser.ParseLanguages`;
  - `<subject>.Should().<Verb>(<arg>)`, `NotBeNull` or `ExceptionVerification`;
  - the range local, array literal and title loop above;
  - one trailing `using (new AssertionScope())` block;
  - the `new DateTime(y, m, d)` / `ToString(Episode.AIR_DATE_FORMAT)` pair. The format
    constant is checked to be `yyyy-MM-dd` at the pin.

  Any other statement skips the whole row: input rewrites, loops, other helpers,
  or transformed subjects. Later `Should` lines
  therefore cannot be harvested past an unsupported statement.
- **Pinned quality helper.** `ParseAndVerifyQuality` is the only helper accepted, and only
  when its declaration's sha256 fingerprint matches the audited pinned body. The Sonarr
  fingerprint is `ba5b2c58…aed4e630` (blob `a0b3e0a0d79489f24c4e3cf57300c4a9746a93ea`).
  The Radarr fingerprint is `7cba186a…eb69a80` (blob `019f7d157bea05d79d8fdf94edad6032865646fa`).
  - Sonarr asserts `Quality == quality`. That quality is resolved through the pinned
    `Quality.cs` declaration (blob `c8537840be10e0944cc3894783af1f44d02f0632`) into
    source and resolution. The modifier is projected as `remux` for `BlurayRaw`, `rawhd`
    for `TelevisionRaw`, `none` otherwise, and omitted for `Unknown`.
  - Radarr asserts source always, resolution only when it is not `Unknown`, and modifier
    only when it is not `NONE`. Unasserted axes stay omitted: there is no inferred
    modifier `none` and no inferred absent resolution.
  - Both helpers also assert the revision version: 2 when the `proper` argument is
    true, 1 otherwise. It is emitted as the partial revision `{"version": n}`.
- **Axis folding.** Lists are emitted only from exact evidence: `BeEmpty`,
  `BeEquivalentTo`/`Equal`, `Single()`, `First()` together with `HaveCount(1)`, or
  `Contain` with a matching `Count`. A language axis asserted only through `Contain`
  (2026-12-24) becomes `language_contains`: the listed languages must all be among the
  parsed languages and any other parsed language is allowed. `Contain` together with
  `First()` and no count stays unprojected as `partial-list-assertion`.
  `SingleOrDefault() == 0` is ambiguous and is skipped. Any conversion failure or
  conflict poisons the whole axis for that row.
- **Revision (Radarr 2026-12-23, Sonarr 2026-12-23).** Each `Revision.Version`, `Revision.Real` and
  `Revision.IsRepack` assertion fills only its own field of a partial revision object,
  for example `{"version": 2}` or `{"is_repack": true, "version": 2}`. Unasserted
  fields are never filled in with defaults, and the evaluator compares only the
  asserted fields. A field asserted twice with different values, a version below 1, a
  negative real, or a repack at version 1 drops the axis for that row. Sonarr uses the
  same projection, so the TV evaluator scores Sonarr revisions with the same masking.
- **Vocabulary.**
  - Sources use `webdl`, `webrip`, `bluray`, `hdtv` (Sonarr Television, Radarr TV),
    `dvd`, `cam`, `telesync`, `telecine` and `workprint`.
  - Modifiers use the Radarr names, lowercased.
  - Languages use ISO 639-1 plus the `Unknown` sentinel. Names without a 639-1 code are
    skipped and counted: Original, SpanishLatino, PortugueseBrazil, Flemish and others.
  - Radarr `HardcodedSubs` raw tokens are not language codes and are not projected.
- **Absence normalisation, counted per kind below.** `""` becomes `null` for strings.
  Radarr `Year`/`TmdbId` 0 becomes `null`. Radarr `Edition` `""`/`null` becomes `[]`
  (draft vocabulary decision, open for review). Absent hardcoded subs become `null`.
  Radarr `QualitySource.UNKNOWN` and Sonarr `Quality.Unknown` (source Unknown,
  resolution 0) become `null` for source and resolution.
- **Rejections (2026-12-24).** A whole-result null check on a context parse projects
  the boolean structure axis `rejected`: `ParseTitle(x).Should().BeNull()` (Sonarr) and
  `ParseMovieTitle(x).Should().BeNull()` (Radarr) assert `true`, and a direct
  `ParseTitle(x).Should().NotBeNull()` asserts `false`. A rejection beside any other
  assertion on the same input is contradictory, so nothing is projected for that input
  (`conflicting-assertions:rejected`). `result.Should().NotBeNull()` on a bound local
  stays neutral, so earlier cases keep their axes. A null check on an attribute parser
  (`QualityParser`, `LanguageParser`) is not a rejection. Folder entries are projected
  the same way.
- **Hints.** Cases with a `ParseTitle`/`ParseMovieTitle`, path-entry or folder-entry
  assertion get the corpus `search_kind`; path entries add `entry: path` and folder
  entries `entry: folder`. Cases from context-free
  attribute parsers get empty hints.
- **Validation.** The emitted values mirror `corpus.go` validation. Both corpora load
  with `LoadProvenance` and `LoadCorpus` from the current `corpus.go` (1447 and 831 cases).

## Not projected (explicitly unmeasured)

- **Generators.** Sonarr has 3 `TestCaseSource` declarations and Radarr has 2. Since
  2026-12-24 they are expanded. Sonarr's own-quality-name table (16 rows) and both
  "other source" tables (14 rows each, four separators per row) are projected: 72 Sonarr
  and 56 Radarr cases. Since the path entry (2026-12-24) the hashed-release lists are
  projected too: 20 Sonarr and 11 Radarr cases asserting title, whole quality and
  group. Every generator row is now emitted. Radarr's commented-out own-quality-name
  table is not discovered.
- **Paths.** Sonarr's `PathParserFixture` contributes 31 inline path cases (season,
  episode, empty absolute numbers, not a full season). Its two multi-episode rows use
  `episodes.Length` and stay skipped (`unsupported-argument`), and Sonarr's
  `ReleaseGroupParserFixture` path test binds a `const` local and stays skipped.
- **Folder mode.** Since 2026-12-24 Radarr's 114 `ParseMovieTitle(x, true)` rows are
  read as folder entries: 109 are emitted (99 `LanguageParserFixture`, 10
  `ParserFixture`), asserting 99 `language_contains`, 7 exact `language`, 1 title and
  2 IMDb id axes. The other 5 name only PortugueseBR or Flemish, which have no ISO
  639-1 code, and are skipped as `no-projectable-assertion`. No emitted folder row has
  a year-first name, so the corpus does not exercise the folder-only rule; synthetic
  tests cover it. The 12 `MovieTitles` loop rows (above) add 12 folder cases.
- **Language.** Most language rows assert containment only. Since 2026-12-24 they are
  projected as `language_contains` (148 Sonarr and 40 Radarr axes, every former
  `contains-only` assertion; folder entries add 99 Radarr axes). Exact language sets
  rest on 22 Sonarr and 11 Radarr cases. Rows naming
  Original or a regional language (SpanishLatino, PortugueseBrazil, Flemish) still poison
  the language axis; they are reviewed exceptions.
- **Revision.** No pinned row asserts a complete revision. Radarr's 286 inline partial
  revision assertions are projected as 280 partial revision axes, and Sonarr's 309 as
  303. None remain unprojected. The "other source" generator cases add 56 version-only
  revision axes to each corpus.
- **Codec, HDR and obfuscation.** The pinned parser tests in these files have no
  projectable assertions for them.
- **Alternate titles (2026-12-24).** Radarr's 12 `MovieTitles` loop rows (folder
  entries) are projected as 12 `title` and 12 `alternate_titles` axes; 9 have an
  alternate title.
- **Absolute ranges and exact array literals (2026-12-24).** Sonarr's 21
  `Enumerable.Range` rows now assert exact `absolute_numbers`, 9 language rows assert an
  exact `language` set from an array literal, and 1 Unicode row (no input rewrite)
  asserts its absolute number. The 3 Sonarr rows asserting
  `SpecialAbsoluteEpisodeNumbers` through `(decimal)` casts are projected since 2026-12-25 without that property, which has no
  corpus axis.
- **Input rewrites.** Since 2026-12-25 the 48 Sonarr `UnicodeReleaseParserFixture` rows
  that rewrite the title with `XmlCleaner.ReplaceUnicode` are projected (see Method).
- **Rejections.** Since 2026-12-24 every inline `Should().BeNull()` row on a context
  parse is projected as `rejected` (31 Sonarr and 23 Radarr rows), plus the two direct
  Sonarr `NotBeNull()` rows as `rejected: false`. Rejection tests built from loops,
  `string.Format`/`Expand` inputs or the wall clock (`[Test]` methods and block
  statements) and `ParseSeasonTitle(...).Should().BeNull()` stay unprojected. No
  folder-mode row asserts a rejection.
- **No corpus axis.** Normalisation, URL-slug, ISO-language, subtitle-file and
  scene-checker fixtures have no corpus axis; they are reviewed exceptions.

## Reviewed exceptions (2026-12-25)

[`arr-exceptions.json`](arr-exceptions.json) is generated from a private export manifest by
[`arr_exceptions.py`](../../internal/domain/releaseparser/eval/arr_exceptions.py), whose class table
was reviewed by hand against the pinned test bodies. Each row entry gives the case ID, the
line in the upstream file (`<repository>/blob/<revision>/<path>#L<line>`), the method name,
the skip reason and the class. Unprojected assertions are listed per reason with their count
and class. The register contains no fixture inputs, expectations or upstream expressions.
`TestSonarrRuntimeFloor` and `TestRadarrRuntimeFloor` read the export's `arr-manifest.json`
and fail on a skipped row without an exception, on a reason or method that changed, on a
stale exception, on any unprojected count that differs, and on a register generated by
another extractor. To re-review after an exporter or pin change, run `arr_exceptions.py` on a
fresh export; it fails and names every row its class table does not cover.

Dispositions: **out-of-scope** (the fixture does not test release-name parsing),
**no-corpus-axis** (the assertion has no axis in the corpus format), **spec-excluded** (the
spec rules the expectation out), **covered-elsewhere** (a synthetic or fuzz test covers the
behaviour) and **deferred** (projectable later with a new vocabulary or a ported helper).

| Class | Disposition | Sonarr rows | Radarr rows | Summary |
| --- | --- | ---: | ---: | --- |
| `iso-code-lookup` | out-of-scope | 23 | 43 | ISO code to Arr language enum lookup |
| `title-normalisation` | out-of-scope | 47 | 39 | matching keys for series, movie and episode titles |
| `cleaned-title-comparison` | deferred | 33 | 15 | titles compared after Arr's cleaning normaliser |
| `url-slug` | out-of-scope | 0 | 75 | URL slug generation |
| `scene-checker` | no-corpus-axis | 13 | 12 | scene-name judgement |
| `subtitle-filename-language` | out-of-scope | 33 | 36 | sidecar subtitle file names (SUB-003) |
| `quality-detection-source` | no-corpus-axis | 25 | 22 | where a quality was detected |
| `original-language-sentinel` | spec-excluded | 7 | 5 | Original as a parsed language (EVL-035) |
| `regional-language` | deferred | 9 | 11 | es-419, pt-BR and Flemish folded by the runtime |
| `wall-clock-dates` | covered-elsewhere | 14 | 0 | inputs from the current date; synthetic test |
| `random-input` | covered-elsewhere | 2 | 2 | random inputs; crap rows and fuzz tests |
| `no-assertion` | covered-elsewhere | 1 | 0 | only asserts no exception; fuzz test |
| `parsing-service` | out-of-scope | 18 | 0 | episode lookup through mocked services |
| `season-title-helper` | no-corpus-axis | 18 | 0 | Sonarr's ParseSeasonTitle helper |
| `unaxed-property` | no-corpus-axis | 7 | 10 | ReleaseTitle, AllTitles, raw subs token, NormalizeImdbId |
| `path-shape` | deferred | 3 | 0 | Path.Combine or array-length paths |
| **total** | | 253 | 270 | |

Unprojected assertions inside emitted rows are reviewed too: `ambiguous-single-or-default`
(Sonarr 120: `SingleOrDefault() == 0` holds for `[]` and `[0]`), `implied-not-null` (covered
by the `implied.accepted` floor count), `unaxed-assertion` (properties without a corpus axis),
and the Original, regional and poisoned language reasons.

The **deferred** classes are the work that would raise coverage further: a regional language
vocabulary (EVL-035 allows `pt-BR`, `es-419`) in the runtime parsers and language conditions,
a port of Arr's cleaning normaliser for cleaned-title comparisons, and two path shapes.

## Reproduce

Follow the [comparison commands](evaluation.md#reproduce) to export both corpora
into a disposable directory and verify the generated provenance. The exporter
rejects output directories inside the Bonnyread checkout.

Two runs produced byte-identical outputs. The counts below were generated by the
extractor (`arr-summary.md`, extractor SHA-256
`0f68192b55b13b2cba2552f09e97541f8ae9b9ffdfff3b2c35381f393e86dff6`). The manifest
also lists full per-file raw SHA-256 values and reasons.

## Generated counts

### sonarr `a8a82905e7cebad06a8414d84124cd13899abb89`

Corpus `sonarr-parsertests` (tv), 1447 cases, sha256 `fcdf148f6c15bbbfd4287f09aae9e3b3b5ed90614ef8e017380f74b7cd8b4b4d`.

| Inline rows discovered | Emitted | Skipped | Commented-out rows (not discovered) |
| ---: | ---: | ---: | ---: |
| 1608 | 1355 | 253 | 23 |

| TestCaseSource declarations | Generator rows | Emitted rows | Emitted cases | Skipped rows |
| ---: | ---: | ---: | ---: | ---: |
| 3 | 50 | 50 | 92 | 0 |

| File | Git blob | Discovered | Emitted | Skipped | Generator rows | Generator cases |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| `AbsoluteEpisodeNumberParserFixture.cs` | `149208a3e49b2d240f1558cb81274e4ece6e2dc2` | 162 | 161 | 1 | 0 | 0 |
| `AnimeMetadataParserFixture.cs` | `52794f6434c47c447cb4c63f8b4cef0c089c9ef1` | 36 | 36 | 0 | 0 | 0 |
| `AnimeVersionFixture.cs` | `90c0ab2ce4a4bd4d8a21498f9262c0fc0353ac35` | 6 | 6 | 0 | 0 | 0 |
| `CrapParserFixture.cs` | `7d55563e1fd3d9964949fc48495adce2fcdd0710` | 30 | 28 | 2 | 0 | 0 |
| `DailyEpisodeParserFixture.cs` | `ca7084fcb44055a1cfc051a4e224a088ad5b8998` | 53 | 39 | 14 | 0 | 0 |
| `ExtendedQualityParserRegex.cs` | `824303f24ea2fb0d433939e8959ff36b4a663d75` | 30 | 30 | 0 | 0 | 0 |
| `HashedReleaseFixture.cs` | `5c62ba81de3924d599e9cfdd96fdbf8bd2b8b933` | 0 | 0 | 0 | 20 | 20 |
| `IsPossibleSpecialEpisodeFixture.cs` | `d810051882b64ec9a445f09552fbd7c8ce540c89` | 5 | 5 | 0 | 0 | 0 |
| `IsoLanguagesFixture.cs` | `4c235369a51eb97c5b7df1c03e74fb3f589fe7fa` | 23 | 0 | 23 | 0 | 0 |
| `LanguageParserFixture.cs` | `960af009e196506155f4907e5bf4cb450f666027` | 218 | 169 | 49 | 0 | 0 |
| `MiniSeriesEpisodeParserFixture.cs` | `de4eb92a20d44bc4f9b2b50744a6168e11ac777c` | 11 | 11 | 0 | 0 | 0 |
| `MultiEpisodeParserFixture.cs` | `84d445c9db0598896c77079d27791ec762f41fa6` | 77 | 77 | 0 | 0 | 0 |
| `NormalizeEpisodeTitleFixture.cs` | `1f94af578290b180edeb2835aac61fff6899ed0b` | 6 | 0 | 6 | 0 | 0 |
| `NormalizeSeriesTitleFixture.cs` | `86ce520eb86f18e488bf2d5a0ffce905928b8521` | 41 | 0 | 41 | 0 | 0 |
| `ParserFixture.cs` | `d9f4af7f39a0abe4161fd68a7e1b581c3a880b08` | 47 | 20 | 27 | 0 | 0 |
| `GetEpisodesFixture.cs` | `637f59b565bdd1859e7b5ecb68f66789e65076b7` | 18 | 0 | 18 | 0 | 0 |
| `GetSeriesFixture.cs` | `d2aa4daab90c2746d9d1eddc3f3dc8b4464cc2af` | 0 | 0 | 0 | 0 | 0 |
| `MapFixture.cs` | `b3aa48f09c1c95ed30cdbb89123ecbf4ea0efd30` | 0 | 0 | 0 | 0 | 0 |
| `PathParserFixture.cs` | `55cb735b169913c14804be881d423b0f47253c31` | 33 | 31 | 2 | 0 | 0 |
| `QualityParserFixture.cs` | `a0b3e0a0d79489f24c4e3cf57300c4a9746a93ea` | 290 | 267 | 23 | 30 | 72 |
| `ReleaseComparerFixture.cs` | `594313a15a53e5808de917cc7d58eef004e0f6e0` | 0 | 0 | 0 | 0 | 0 |
| `ReleaseGroupParserFixture.cs` | `6d7c59df9ca17a3668a6f40239eb8826253aabc8` | 151 | 151 | 0 | 0 | 0 |
| `SceneCheckerFixture.cs` | `a2d91c29f601057a24cdf2dd840b0aeca10dc253` | 13 | 0 | 13 | 0 | 0 |
| `SeasonParserFixture.cs` | `41f4c40704d1e799a4ef1f6fc7a8697c48e72176` | 64 | 64 | 0 | 0 | 0 |
| `SeasonTitleParserFixture.cs` | `1e5ef316b9db8aaae43b824116fafb463d61b3fd` | 21 | 3 | 18 | 0 | 0 |
| `SeriesTitleInfoFixture.cs` | `9d21862fa4ca3840d7faa965ce5266f30f8fc794` | 0 | 0 | 0 | 0 | 0 |
| `SingleEpisodeParserFixture.cs` | `8dc803854d99920a34f402487b9232b3e9a8a460` | 185 | 185 | 0 | 0 | 0 |
| `SubGroupParserFixture.cs` | `05c3f3a6a31484e0a70c9b6d5571cc450d4f07af` | 1 | 1 | 0 | 0 | 0 |
| `UnicodeReleaseParserFixture.cs` | `2e3a3583b6fd3d249fe532b67e04bf37c3bfd4d3` | 56 | 56 | 0 | 0 | 0 |
| `UrlFixture.cs` | `2f8764d4b142090a8988800744fc8ab7648206d1` | 31 | 15 | 16 | 0 | 0 |
| `ValidateParsedEpisodeInfoFixture.cs` | `656a06b8ff6241eef4c9ecaab716d9d86da6b36e` | 0 | 0 | 0 | 0 | 0 |

| Axis | Count |
| --- | ---: |
| `absolute_numbers` | 620 |
| `full_season` | 620 |
| `title` | 610 |
| `seasons` | 507 |
| `episodes` | 418 |
| `revision` | 359 |
| `resolution` | 352 |
| `source` | 352 |
| `modifier` | 348 |
| `group` | 271 |
| `language_contains` | 148 |
| `air_date` | 37 |
| `hash` | 36 |
| `rejected` | 33 |
| `language` | 22 |
| `year` | 18 |
| `partial_season` | 14 |
| `multi_season` | 13 |
| `special` | 7 |
| `possible_special` | 5 |
| `air_date_part` | 4 |

| Row skip reason | Count |
| --- | ---: |
| `unsupported-subject` | 138 |
| `no-projectable-assertion` | 51 |
| `block-statement` | 45 |
| `helper-call-not-expanded` | 11 |
| `unparsed-argument` | 5 |
| `unsupported-argument` | 2 |
| `unsupported-statement` | 1 |

| Generator row skip reason | Count |
| --- | ---: |

| Unprojected recognised assertion (all rows) | Count |
| --- | ---: |
| `ambiguous-single-or-default-zero:episodes` | 120 |
| `no-corpus-axis:quality.ResolutionDetectionSource` | 23 |
| `no-corpus-axis:quality.SourceDetectionSource` | 23 |
| `no-corpus-axis:episode.SeriesTitleInfo.TitleWithoutYear` | 18 |
| `axis-poisoned:language` | 12 |
| `no-corpus-axis:episode.SpecialAbsoluteEpisodeNumbers` | 12 |
| `no-corpus-axis:episode.IsSeasonExtra` | 8 |
| `language-without-iso639-1:Original` | 7 |
| `language-without-iso639-1:SpanishLatino` | 6 |
| `no-corpus-axis:episode.SeriesTitleInfo.AllTitles` | 6 |
| `implied-not-null-check` | 4 |
| `no-corpus-axis:episode.IsSeasonTitle` | 3 |
| `no-corpus-axis:episode.SeasonPart` | 3 |
| `language-without-iso639-1:PortugueseBrazil` | 2 |
| `no-corpus-axis:episode.Quality.Quality` | 2 |
| `no-corpus-axis:episode.Quality.ResolutionDetectionSource` | 2 |
| `no-corpus-axis:episode.Quality.SourceDetectionSource` | 2 |
| `language-without-iso639-1:Flemish` | 1 |
| `no-corpus-axis:episode.IsSplitEpisode` | 1 |
| `no-corpus-axis:episode.ReleaseTitle` | 1 |

| Absence normalization in emitted rows | Count |
| --- | ---: |
| `empty-string-to-null` | 48 |
| `year-0-to-null` | 8 |
| `sonarr-quality-unknown-to-null` | 4 |

### radarr `c90668a520664ad0c91812cfee57c41928ad2148`

Corpus `radarr-parsertests` (movie), 831 cases, sha256 `ddfe169d099072c8bd12fe54fd4086f44d89c4886e5ec289fdbab9f81fae44b6`.

| Inline rows discovered | Emitted | Skipped | Commented-out rows (not discovered) |
| ---: | ---: | ---: | ---: |
| 1034 | 764 | 270 | 1 |

| TestCaseSource declarations | Generator rows | Emitted rows | Emitted cases | Skipped rows |
| ---: | ---: | ---: | ---: | ---: |
| 2 | 25 | 25 | 67 | 0 |

| File | Git blob | Discovered | Emitted | Skipped | Generator rows | Generator cases |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| `AnimeVersionFixture.cs` | `de247adbb46933986d692fd8168c2216c80302f1` | 6 | 6 | 0 | 0 | 0 |
| `CrapParserFixture.cs` | `a9b328b0d275bcccaf7a6a740da8dc0ff145bd65` | 25 | 23 | 2 | 0 | 0 |
| `EditionParserFixture.cs` | `ecea2d5c38529017638e147d47c03308def7aaab` | 49 | 49 | 0 | 0 | 0 |
| `ExtendedQualityParserRegex.cs` | `88e3f6fc9b02f11dc43dd4b252e61e3b1e0fd518` | 30 | 30 | 0 | 0 | 0 |
| `HashedReleaseFixture.cs` | `35cb2927bb07aebca5c7366b7fa5ad49dae4cb17` | 0 | 0 | 0 | 11 | 11 |
| `IsoLanguagesFixture.cs` | `0d398a771a580b3d6cfefa15333e27f644432369` | 43 | 0 | 43 | 0 | 0 |
| `LanguageParserFixture.cs` | `2a534987d59f2467794bc90bd3db985c1c6d7d68` | 195 | 143 | 52 | 0 | 0 |
| `NormalizeTitleFixture.cs` | `565bb1e76840fcae691185d6435b2449a26ba639` | 39 | 0 | 39 | 0 | 0 |
| `ParserFixture.cs` | `c17186db2a2dcdabade3119a111cf51f104b017d` | 111 | 101 | 10 | 0 | 0 |
| `GetMovieFixture.cs` | `00dfeda3abe2b7e231d5f11ae56cfcb144ed4ff3` | 0 | 0 | 0 | 0 | 0 |
| `MapFixture.cs` | `c0ab1eb7c254a2dc35569761f6dd4d5114813a08` | 0 | 0 | 0 | 0 | 0 |
| `ParseQualityDefinitionFixture.cs` | `4041fc3209857d95ae3a9d925a96d2d9a6db1adc` | 0 | 0 | 0 | 0 | 0 |
| `QualityParserFixture.cs` | `019f7d157bea05d79d8fdf94edad6032865646fa` | 273 | 251 | 22 | 14 | 56 |
| `ReleaseGroupParserFixture.cs` | `48d4899b66ab6e96938eec7119b111a4ea126493` | 154 | 154 | 0 | 0 | 0 |
| `RomanNumeralConversionFixture.cs` | `02b207526fce95ac1eb5af5209311c9bd6106c95` | 0 | 0 | 0 | 0 | 0 |
| `SceneCheckerFixture.cs` | `09ff6deba93d25c00d30a5c2dca0be9398b314ed` | 12 | 0 | 12 | 0 | 0 |
| `SlugParserFixture.cs` | `a50d8e34fe882b6872bc1c2d0bc326c1a6b870ab` | 75 | 0 | 75 | 0 | 0 |
| `UrlFixture.cs` | `6a1ec22216ad9897a9bbb2b1a84659cb311cb32f` | 22 | 7 | 15 | 0 | 0 |

| Axis | Count |
| --- | ---: |
| `revision` | 336 |
| `source` | 312 |
| `resolution` | 300 |
| `group` | 181 |
| `language_contains` | 139 |
| `title` | 90 |
| `editions` | 76 |
| `modifier` | 74 |
| `year` | 35 |
| `rejected` | 23 |
| `alternate_titles` | 12 |
| `language` | 11 |
| `hardcoded_subs` | 4 |
| `tmdb_id` | 4 |
| `imdb_id` | 2 |

| Row skip reason | Count |
| --- | ---: |
| `unsupported-subject` | 184 |
| `no-projectable-assertion` | 36 |
| `block-statement` | 24 |
| `unsupported-local` | 15 |
| `unsupported-accessor` | 6 |
| `unparsed-argument` | 5 |

| Generator row skip reason | Count |
| --- | ---: |

| Unprojected recognised assertion (all rows) | Count |
| --- | ---: |
| `no-corpus-axis:quality.ResolutionDetectionSource` | 22 |
| `no-corpus-axis:quality.SourceDetectionSource` | 22 |
| `axis-poisoned:language` | 8 |
| `language-without-iso639-1:Original` | 5 |
| `hardcoded-subs-raw-token` | 4 |
| `language-without-iso639-1:PortugueseBR` | 4 |
| `language-without-iso639-1:Flemish` | 1 |

| Absence normalization in emitted rows | Count |
| --- | ---: |
| `absent-edition-to-empty-list` | 20 |
| `year-0-to-null` | 7 |
| `absent-hardcoded-subs-to-null` | 4 |
| `source-unknown-to-null` | 4 |
