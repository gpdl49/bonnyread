# Offline Cardigann v11 coverage

The command is a thin wrapper around the [`engine`](../../engine) package, which the runtime `cardigann` driver also uses. The synthetic lanes named below as `testdata/…` live in [`engine/testdata`](../../engine/testdata).

The P1 feed is Prowlarr/Indexers at [commit 223d3b12ee8504ae5175746c6a2ce95a475e5951](https://github.com/Prowlarr/Indexers/commit/223d3b12ee8504ae5175746c6a2ce95a475e5951), the revision recorded in the [sizing audit](../../../../../docs/verification/duplication-and-sizing.md). Its [root tree](https://api.github.com/repos/Prowlarr/Indexers/git/trees/a864d999ed2c9ac519e72c038e078959c76e2202?recursive=1) records `definitions/v11` as `5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800`. For another revision, independently obtain the tree ID from the trusted full commit, for example with `git rev-parse '<full-commit>:definitions/v11'` in the upstream repository.

The command verifies the immutable local directory against that tree ID before parsing. Supply the complete flat directory with original Git executable bits, including non-YAML files. The tool reads regular files only and caps the tree at 2,048 files, 1 MiB per file and 64 MiB total. It handles definitions and fixture response bodies as input data. The renderer has no site transport and reports filenames, counts, source locations, and fixed failure codes.

## Reproduce the pinned measurement

Stage the archive in a temporary directory outside the source tree. With cached Go dependencies, run from Bonnyread's root in fish:

```fish
set rev 223d3b12ee8504ae5175746c6a2ce95a475e5951
set tree 5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800
set scratch (mktemp -d)
curl -fsS -o "$scratch/source.tgz" "https://codeload.github.com/Prowlarr/Indexers/tar.gz/$rev"
tar -xzf "$scratch/source.tgz" -C "$scratch" "Indexers-$rev/definitions/v11"
set dir "$scratch/Indexers-$rev/definitions/v11"
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory -report-invalid -dir "$dir" -tree "$tree" > "$scratch/compile.json"
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory -render -dir "$dir" -tree "$tree" > "$scratch/render.json"
shasum -a 256 "$scratch/compile.json" "$scratch/render.json"
jq -r '.RejectedYAML[]?, (.Files[] | select(.Render.Failures) | .File as $file | .Render.Failures[] | [$file,.Line,.Column,.Stage,.Kind] | @tsv)' "$scratch/render.json"
```

Both commands exit 0 at the pin: every file decodes and every brace candidate compiles.

| Measurement | `c8812db` | `d10f737` (#78 lane) | `21bb795` | Current |
| --- | ---: | ---: | ---: | ---: |
| Single YAML documents decoded | 553 / 557 | 553 / 557 | 553 / 557 | 557 / 557 |
| Brace candidates compiled | 990 / 5,150 | 5,117 / 5,150 | 5,149 / 5,150 | 5,182 / 5,182 |
| Rejected brace candidates | 4,160 | 33 | 1 | 0 |
| Search input strings compiled | 1,201 / 2,957 | 2,942 / 2,957 | 2,957 / 2,957 | 2,978 / 2,978 |
| Decoded files with zero candidate compiler failures | 25 / 553 | 525 / 553 | 552 / 553 | 557 / 557 |
| Brace candidates rendered in both synthetic contexts | — | 5,117 / 5,150 | 5,149 / 5,150 | 5,182 / 5,182 |

The denominators grew because the four documents that used to be rejected now decode (see [Residual closure](#residual-closure)).

| Report | SHA-256 |
| --- | --- |
| `c8812db` compile | `12848be5abaa3f4976cce4e4ab0f50b33d59a90b5f3efcb228260873f97dea0c` |
| `d10f737` compile | `2e6c2e803795beb796bb729179abc80b6ba8d1ba434d48ddfc82f0599d0deee6` |
| `d10f737` render | `36443491c54c2405ee3e5ddb518d9b7f90760526da8640176f79ce66c4eeef96` |
| `21bb795` compile | `ef8feedb14b4d79897eb5fa36447bd2279580121ee5d7a407f40c4d08c439916` |
| `21bb795` render | `f38661f44f31576bcb72ca487aae4c1aa9f2165bdde50258e00cf75dd50f6ed6` |
| Current compile | `abd8f7f58e9e49e575d4311a2a770af70564ba9ac1aba50d388db1bbf0858333` |
| Current render | `e94d84014c4ddb09b1febc584f7fc287f47fe2505b2c791a4683212ad5b06fb2` |

A brace candidate is a physical YAML string scalar that contains an opening or closing double brace, including map keys. The scan uses decoded scalar values and skips comments and alias references. The denominator can include metadata. `SearchInputs` counts physical string values, including static literals, directly under `search.inputs` or `search.paths[].inputs`. These compiler measurements overlap.

Render mode executes each compiling candidate with an empty context and a deterministic populated context. It counts execution success in those two scenarios, including skipped branches. Expected outputs are asserted independently in the golden lane. The interpreter supports `re_replace` with literal patterns and substitutions, .NET captures, Unicode block normalization, and case-sensitive matching by default. It caps regex input and output at 32 KiB, allows up to 1,024 match calls per replacement, and gives each template render a shared 250 ms regex budget checked between matches, with the platform's 100 ms per-match timeout in production. `.DownloadUri.AbsoluteUri`, `.AbsolutePath`, and `.Query.<key>` use a caller-supplied absolute HTTP(S) URL. Query lookups use the first decoded value.

No residual template or YAML failure remains at the pin. The five residuals listed at `21bb795` (`1337x`, `arabtorrents`, `btarg`, `swarmazon-api`, `tormac`) are closed as described in [Residual closure](#residual-closure).

## Offline v11 schema and filter regex validation

Add `-validate` to compile `schema.json` from the same verified tree and validate each definition before its template and fixture checks. Validation also checks standalone `regexp` and `re_replace` filters in v11 selector blocks and the search keyword and preprocessing lists. The command uses JSON Schema draft 2019-09 with format assertions and local schema references. It disables external schema loads. For the pinned feed, `schema.json` comes from the archive. The golden harness has its own project-authored schema for the synthetic definitions.

Each decoded definition includes `Validation.Errors`, `Validation.Warnings` and up to 16 issues. Issues use source line and column and a keyword or fixed code. Counts include omitted issues. Extra properties are warnings, and hard issues take precedence in the detail limit. The YAML conversion preserves scalar types and the spelling of mapping keys, including numeric category IDs and boolean-looking case labels. It rejects duplicate keys, aliases, merge keys, unsupported values and inputs beyond the depth or node limit. YAML rejections appear in `RejectedYAML` and `YAMLFailures` independently of schema findings. Schema and filter errors, rejected YAML and template compile failures set exit status 1 in validation mode.

`FilterRegex` counts encountered filters by name, compilations, and completed synthetic probes, per definition and for the tree. A `regexp` takes one string (scalar or single-item list). A `re_replace` takes two strings (pattern and .NET substitution). Arguments are limited to 8 KiB each. Both filters use case-sensitive .NET matching with inline options and named Unicode block normalization. The probe uses one fixed synthetic input. Each match uses the shared 100 ms default timeout. The replacement probe caps output at 32 KiB and checks its 250 ms deadline between matches. A completed probe can match, replace, or leave the input unchanged. Row predicates such as `andmatch` and string filters such as `validate` are excluded. Failure details use fixed codes and source coordinates.

```fish
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -validate -render -dir "$dir" -tree "$tree" > "$scratch/validation.json"
jq -r '.YAMLFailures[]?, (.Files[] | select(.Validation.Errors > 0 or .Validation.Warnings > 0) | {File, Validation})' "$scratch/validation.json"
shasum -a 256 "$scratch/validation.json"
```

All 557 definitions at the pin pass schema and filter regex validation with zero warnings. All 1,833 standalone filter regexes (301 `regexp`, 1,532 `re_replace`) compile and complete the synthetic probe. The combined `-validate -render` report exits 0 and its SHA-256 is `104a9cbedfa53043e2289e9c1fce2272a2ffcbd1d3d91e412bb154a58344ba84`. At `21bb795`, 553 decoded definitions and 1,765 regexes passed and four files failed YAML decoding. The combined schema and render report exits 1 for those four files and the existing `1337x.yml` template compile error. Its SHA-256 is `d8306caf783414736b5f53df5610ed2f3f78ae68f087b22148c51df0f18bc331`.

## Golden request and Release assertions

Run the self-contained synthetic lane from Bonnyread's root:

```fish
set golden internal/acquisition/cardigann/engine/testdata/golden
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$golden/definitions" -tree 317b6419626247b0e3849cc9c0226247b5c62fee \
  -validate -fixtures "$golden/cases.json"
```

A local manifest binds its cases to the verified tree. Each key under `Definitions` is a YAML filename. Each case supplies a zero-based search path index (default 0), explicit render values, a response URL and an inline JSON body. The expected raw path, merged input values and ordered normalized Releases are required. An empty expected result is written as `[]`. The report identifies failures by definition, one-based case index and failure code, and returns status 1 for a missing fixture, unsupported extraction or assertion failure.

The five synthetic cases passed across two project-authored definitions. The Lantern cases exercise nested records and category inputs. The Orchard cases exercise top-level arrays, path selection, merged inputs, January year rollover, ordered field filters, case-sensitive Unicode capture, relative URLs and ordered Releases. The mixed response asserts that the row with a mismatched prefix is omitted and the later row survives. A separate nonempty response asserts that a failed capture can leave zero Releases. Both definitions also have an empty response case. The golden report SHA-256 is `cb6e3bb417649684c7b86128f063b1a71e16989b7981fafb47e332f64c0bbc2a`.

The fixture extractor applies literal `regexp` and `re_replace` filters, and the date, `querystring`, `append` and `replace` filters described below, in YAML order after selecting a scalar or rendering field text. Subsequent fields can read the filtered value through `.Result`. A `regexp` returns group 1 of the first match, or empty text if that group is absent. A `re_replace` uses .NET replacement syntax and preserves the input on a non-match. Filter timeouts drop the row, as do filtered titles or download values that are blank. Invalid filter definitions, unsupported filter types and exhausted work or size limits fail the fixture with fixed codes. The extractor caps filter arguments at 8 KiB, chains at 128 filters across all fields, and filter values at 32 KiB. It checks a two-second response deadline between matches, uses the shared default 100 ms match timeout and inherits the wrapper's 1,024 match-call cap per replacement.

The extractor handles dotted object selectors, parent selectors and bounded arrays for JSON responses, the bounded HTML selector subset below, the row and selector modifiers described below, the torrent Release fields and typed conversions described below, and HTTP(S) URL resolution, and the [XML, `categorydesc` and `magnet`](#xml-responses-categorydesc-magnet-and-noresultsmessage) support described below. The remaining row modifiers, field-name modifiers, dynamic filter replacements, preprocessing, login and download steps remain open. The capture adapter uses the shared wrapper for pattern validation and normalization and exposes timeouts to the offline extractor. A shared capture API with Cardigann timeout metrics remains needed for the live engine.

The pinned upstream measurements above cover schema, compilation and synthetic probes or rendering.

## HTML row and field selectors

A v11 search path without a `response` block is parsed as HTML, as in Cardigann; the v11 schema allows only `json` and `xml` as explicit types. An HTML case supplies its response body as one JSON string. The body is parsed with the HTML5 algorithm of `golang.org/x/net/html`, so unclosed and stray tags are repaired, not rejected. The parsed tree is capped at 131,072 nodes and depth 512, and the existing 1 MiB body and 1,024 row limits apply.

`rows.selector` selects rows in document order. Each field follows Cardigann's HTML selector block. The row itself is used when it matches the field selector, otherwise its first matching descendant, or the row when the field has no selector. `remove` then detaches matching descendants, and the removal persists for later fields of the same row. The value is the `attribute` (ASCII case-insensitive name) or the text content, trimmed of Unicode white space before filters run. A selector or attribute that does not match leaves the field unset, so `.Result.<field>` renders empty. A row without a title or download value is not a Release. HTML fields accept `selector`, `attribute`, `remove`, `text`, `filters` and the `optional`, `default` and `case` modifiers below. Field-name modifiers such as `title|append` fail with `unsupported-field-modifier`.

The selector subset is: type selectors and `*`, `#id`, `.class`, `[attr]` and `[attr=v]`, `~=`, `^=`, `$=` and `*=` with quoted or identifier values; `:first-child`, `:last-child`, `:nth-child(N|odd|even)`, `:not(compound)` and AngleSharp's case-sensitive `:contains("text")`; descendant, `>`, `+` and `~` combinators; and up to 16 comma-separated groups of up to 16 compounds in 1 KiB. Escapes, namespaces, attribute flags, templated selectors, other pseudo-classes and pseudo-elements fail with `unsupported-selector`. Matching charges every compound test and text node to a per-case budget of 4,194,304 steps and fails with `selector-limit` when it runs out. A body that is not one JSON string fails with `response-html`.

Run the synthetic HTML lane from Bonnyread's root:

```fish
set html internal/acquisition/cardigann/engine/testdata/html
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$html/definitions" -tree 5464bfd8b05496b39d66772f40bda3ba5d44e873 \
  -validate -fixtures "$html/cases.json"
```

The four synthetic cases passed across two project-authored definitions, with hand-derived normalized Releases. The Heron cases exercise a table with a header row excluded by `:not`, `^=` and `$=` attribute selectors, `nth-child` and `last-child` cells, `remove`, attribute values, a `regexp` category and a `re_replace` count, dates read through the date field subset, relative and absolute URLs, a row without a download link that is dropped, and an empty table. The Kestrel cases exercise comma-grouped child selectors, `:contains` with `+` and `~`, a field read from the row itself, a text field over an intermediate `.Result`, rows missing a title label or download attribute, nested and outside elements that are not rows, and an empty listing. The report SHA-256 is `5b2d18651a3309bd5f0391fb3fd26e7c21f12c195edb70b472cf96e88b321214`. Unit tests cover malformed markup, unsupported definitions and selectors, body, depth, node, row and selector budget limits, redaction of fixture values from reports, and the same cases in recorded mode.

## Recorded per-definition response fixtures

Add `-recorded` with a separately supplied local directory of recorded responses, and `-recorded-tree` with that directory's Git tree ID. The command verifies the fixture directory as its own flat Git tree, with the same regular-file and executable-bit rules as the definitions directory. The limits are 2,048 files, 8 MiB per file and 128 MiB total. Keep the directory outside the source tree. The command reads only local files and has no site transport. `-recorded` implies `-render`, cannot be combined with `-fixtures`, and works with `-validate`.

```fish
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -validate -dir "$dir" -tree "$tree" -recorded "$fixtures" -recorded-tree "$fixtures_tree" > "$scratch/recorded.json"
jq '.Recorded' "$scratch/recorded.json"
jq -r '.Files[] | select(.Fixtures.Failures or .Fixtures.Render.Failures) | {File, Fixtures}' "$scratch/recorded.json"
```

Each covered definition has one `<definition filename>.json` file, such as `lantern.yml.json`. Files without the `.json` extension, such as a provenance note, count toward the tree ID and are otherwise ignored. A fixture file has this form, and unknown fields make it invalid:

```json
{
  "Tree": "<40-hex definitions tree>",
  "Definition": "lantern.yml",
  "Blob": "<40-hex Git blob ID of the definition file>",
  "Cases": [ { "Values": {}, "ResponseURL": "https://example.invalid/api", "Body": {}, "WantPath": "/api", "WantInputs": {}, "WantReleases": [] } ]
}
```

Cases use the golden case format above, with at most 64 cases per definition. Before running cases, the command checks that the fixture's tree, filename and definition blob match the verified definitions. This marks fixtures stale after an upstream definition changes. Each case then gets the golden request and normalized Release assertions. Each compiled brace candidate in the definition is executed with each case's render values. A template counts as rendered only if every case executes it without error. Like synthetic rendering, this checks execution, not output. Expected output is asserted only through the request path, inputs and Releases.

Each definition's `Fixtures` result holds case counts, failures by one-based case and fixed code, and `Render` counts. Render failures carry the case, source line, column and fixed code. The top-level `Recorded` summary counts definitions in the verified tree as `Covered`, `Passed`, `Missing`, `Invalid` (malformed, absent or empty case list, or over the case limit), `Stale` (`pin-tree`, `pin-definition` or `pin-blob`) and `Rejected` (YAML decoding failed). It also has case and template totals and `FailuresByKind`. `Passed` also requires every brace candidate of the definition to compile. `.json` files that name no YAML definition are counted in `UnknownFixtures` without their names. Reports contain definition filenames, counts, source coordinates and fixed codes, never fixture values, URLs, bodies or decoder messages. Output is deterministic for a given pair of trees. Exit status is 1 if any definition is missing, invalid, stale, rejected or failing, or if an unknown fixture exists.

The committed `testdata/recorded` directory (tree `388bf179e18226a6180545ec1e2a3a1c4149c656`) holds synthetic fixtures for the two project-authored golden definitions, built from `cases.json`. All five cases pass and all 11 compiled templates render. The report SHA-256 with `-validate` is `1c6d3cd5ff119b3ea022aa199e96eb8a4372d9901ea10866f2e9ba2071a3ce76`. Responses recorded from public indexers for the pinned Prowlarr feed live in `internal/acquisition/cardigann/testdata/prowlarr/recorded` and run in CI; see [Golden suite in CI](#golden-suite-in-ci). Run directly with `-recorded`, every definition without a fixture is reported missing. The extractor limits above still apply. Definitions which use selectors outside the HTML subset, row or field-name modifiers outside the subset below, size or date values outside the subsets below, or preprocessing, fail with fixed `unsupported-*` codes even when a fixture is supplied. The lane reads a supplied search response, so login and download blocks are not exercised. [Recorded extraction blockers](#recorded-extraction-blockers) lists these failures per definition without fixtures. Recorded cases run with the definition's category maps and public-magnet rule, as `Definition.Releases` does at runtime, so they assert the Releases the live engine would return; the synthetic golden lanes run without them.

## Golden suite in CI

`-suite` runs every offline stage over each definition of a verified tree and reduces the result to a sorted list of `stage:code` failures per definition. The `cardigann-golden` job in `.github/workflows/check.yaml` runs it over the pinned Prowlarr feed with `scripts/check-cardigann-golden` and compares the result with the committed [`expected-failures.json`](../../testdata/prowlarr/expected-failures.json). A failure missing from that file fails the job, and so does a listed failure that no longer occurs. Fixing a definition therefore means removing its entry in the same change. The job writes a Markdown summary and uploads `suite.json` (per-definition results) and `report.json` (the full inventory report) as the `cardigann-golden` artifact.

| Stage | Checks | Codes |
| --- | --- | --- |
| `yaml` | the file decodes as one YAML document (load) | YAML projection kinds |
| `schema` | v11 schema and standalone filter regexes (`-validate`) | schema keywords, fixed filter codes |
| `compile` | every brace candidate compiles | template compile kinds |
| `render` | every compiled candidate executes in the synthetic contexts (`-render`) | template error kinds |
| `parse` | the runtime parser (`engine.Parse`) accepts the definition | `DefinitionError` codes |
| `request` | the runtime builds at least one search request on the site's own host (OPN-142) for keyword and RSS searches, and for TV and movie searches where caps declare them | `<query>:<code>`, `<query>:none`, `<query>:off-site-url`, `no-link` |
| `blocker` | static constructs the recorded extractor cannot run (`-blockers`) | `<kind>` or `<kind>:<detail>` |
| `recorded` | the definition's recorded fixture, when one exists | fixture failure kinds, `render-<kind>` |

A definition without a recorded fixture is counted as uncovered, not as a failure. The suite runs request building with a fixed clock, the definition's first link as the base URL and default settings. It reports filenames, counts and fixed codes only. The pin in `expected-failures.json` must equal `definitions.DefaultPin`, which `TestGoldenSuitePin` checks. To move the pin, update `DefaultPin`, run `scripts/check-cardigann-golden --write-expected`, re-record or delete the stale fixtures, and review the diff. The script fetches the commit's tarball into a temporary directory and deletes it afterwards. Definitions are never written inside the repository (ACQ-036).

At the pin (2026-12-26), all 557 definitions decode, validate, compile, render, parse and build 2,146 requests. 497 have no failure in any stage. Sixty are listed:

| Failure | Definitions |
| --- | ---: |
| `blocker:unsupported-selector:templated` | 45 |
| `request:*:off-site-url` (search API on another host: `abnormal-api`, `animetosho-xyz`, `polishtracker-api`, `thepiratebay`, `v3x`, `yggreborn-api`, `yts`) | 7 |
| `blocker:unsupported-rows-dateheaders` | 3 |
| `blocker:unsupported-selector:syntax` | 2 |
| `blocker:search-path` | 2 |
| `blocker:unsupported-field-modifier:append` | 1 |

### Recording fixtures

`cmd/cardigannrecord` records public searches of one definition. It refuses definitions with a login block, sends no credentials or cookies, and identifies itself with a fixed User-Agent. It removes scripts, styles, frames, comments, hidden form values and meta tokens from HTML, and replaces string values under person keys (`username`, `uploader`, `author` and similar) in JSON with `redacted`. It then snapshots the expected path, inputs and Releases from the offline extractor and checks that the case replays. Review the Releases and the body before committing: the snapshot asserts current behaviour, not correctness.

```fish
set out internal/acquisition/cardigann/testdata/prowlarr/recorded
go run ./internal/acquisition/cardigann/cmd/cardigannrecord -dir "$dir" -tree "$tree" -out $out -definition linuxtracker.yml -q debian
sh scripts/check-cardigann-golden
```

Pick queries whose results are freely redistributable, and add a row to the fixture directory's README. Four definitions are recorded: `internetarchive` (100 Releases), `linuxtracker` (two cases, 25 Releases each), `thepiratebay` (22, recorded offline only: its search API is on another host, so the runtime refuses it under OPN-142) and `nyaasi` (a real no-results page).

Two engine gaps found while recording on 2026-12-26 were fixed against Prowlarr's source, and the affected definitions were then recorded:

- ISO dates with a trailing zone such as archive.org's `2021-10-25T16:44:43Z` failed with `unsupported-date`. The date field now follows DateTimeRoutines' yyyy-mm-dd path in full: a time after `T`, spaces, a comma or `at`, optional seconds, `AM`/`PM` and a `UTC`/`GMT`/`CST`/`EST` name. The time must be followed by the end or a non-word character, so `16:44:43Z` backtracks to `16:44` and drops the seconds, exactly as Prowlarr does. The zone is ignored, because `FromFuzzyTime` returns the civil time. Text after the date that is not such a time, or a time out of range, leaves the date at midnight. Values a dd/mm/yy form could match, and invalid dates, stay unsupported.
- One HTML row failed the whole linuxtracker response. Its seeders cell reads `19 +780 ext`, and seeders and leechers were passed through as raw text. They now follow `ParseUtil.CoerceInt` and `CoerceLong`: only digits, dots and commas count (`19780` here, as in Prowlarr), and 5,000,000 or more reads as zero. In addition, an HTML or XML row whose Release cannot be built (an unusable download or details link, an overflowing count) is skipped, as Cardigann's per-row catch does, and the other rows are returned. JSON rows still fail the response, because Cardigann has no per-row catch for them. Skipped rows are not counted or logged.

Attempts that could not be recorded: `btetree` (Cloudflare challenge), `uindex` (HTTP 403), `torrentproject2` and a second `nyaasi` query (connection reset). These sites block automated clients, and the recorder does not work around that. A `limetorrents` recording and an `internetarchive` recording for `ubuntu` were discarded because their results listed works that are not freely redistributable.

Private-tracker definitions (476 of 557 are not `type: public`) need accounts to record and remain uncovered.

## Row filters and selector modifiers

The extractor follows the v11 schema's `RowsBlock` and `SelectorBlock` at the pin and Prowlarr's `CardigannParser` for the most common modifiers. A text search of the pinned tree finds `case:` keys in 394 definition files, `optional: true` in 335, uncommented `andmatch` row filters in 60, `rows.after` in 13 and `rows.count` in 11.

Field selector blocks, for JSON and HTML:

- `optional: true` makes a field that is missing, fails its case block or is blank after its filters use its `default`. The default is template text, rendered with the row's `.Result` values so far and not filtered. A blank or absent default leaves the field unset. A filter timeout leaves an optional field unset without its default and drops the row for a required field. `default` without `optional: true` is ignored, as in Prowlarr; the schema rejects it in validation mode.
- `case` maps keys to template text, tried in YAML order, and its output replaces the selected value before filters run. HTML keys are selectors in the subset above, matched against the selection or its descendants after `remove`; `case` takes precedence over `attribute`. JSON keys are compared with the untrimmed selected value, and `*` matches any value, including a missing one. A case block without a match leaves an HTML field unset and fails a required JSON field.
- `text`, `default` and case values may be strings or numbers; numbers keep their YAML spelling. A case block holds 1 to 64 entries with distinct non-null scalar keys.
- A missing or `null` JSON value fails a required field with `invalid-field`, because Cardigann fails the whole response, and leaves an optional field unset. Selected JSON values are trimmed of white space before filters, and JSON booleans read as `True` and `False`, as Newtonsoft.Json converts them. JSON arrays follow the subset in [JSON arrays and parent selectors](#json-arrays-and-parent-selectors); JSON objects still fail with `invalid-field`.

Rows block:

- `filters` accepts `andmatch` and `strdump`, at most 16. Prowlarr ignores the arguments of both, so any scalar or list of scalars is accepted. `strdump` has no effect. `andmatch` drops Releases whose title does not contain the search terms, as Prowlarr's `FilterReleasesByQuery` does: `.Keywords` is split on runs of non-word characters (.NET `\w`), terms of one UTF-16 code unit and the words `and`, `the`, `an` and `of` are dropped, and a title must contain the only term or at least two terms, ignoring case. A search without remaining terms keeps nothing. Blank keywords, or a non-blank `.Query` value for `IMDBID`, `IMDBIDShort`, `TMDBID`, `TVDBID`, `TVRageID`, `TVMazeID`, `TraktID` or `DoubanID`, leave the rows unfiltered. Go lowercasing approximates .NET's invariant-culture comparison, and Releases here have no description, which Prowlarr also searches.
- `after` (HTML, an integer up to 16) appends the child nodes of the following `after` selected rows to each row and drops them. Rows that do not divide into complete groups fail with `rows-after`, as Cardigann fails the response. Zero or a negative value has no effect.
- `count` (JSON) is a selector block evaluated against the whole document before the rows. A value that parses as a 32-bit integer below one yields no Releases, and every runtime failure of the count selector is ignored, as in Prowlarr.
- `missingAttributeEqualsNoResults: true` (JSON) reads a missing or `null` rows value as no Releases.

`attribute` and `multiple` in a JSON rows block follow [JSON arrays and parent selectors](#json-arrays-and-parent-selectors). `dateheaders`, `optional`, `case`, `remove` and `text` in a rows block, `attribute` and `multiple` in an HTML rows block, `after` in a JSON rows block and `count` or `missingAttributeEqualsNoResults` in an HTML rows block fail with `unsupported-rows-<lowercase key>`. Other rows keys and malformed `after` or boolean values fail with `unsupported-rows`, and other row filters or malformed row filter lists with `unsupported-row-filter`.

Run the synthetic modifier lane from Bonnyread's root:

```fish
set modifiers internal/acquisition/cardigann/engine/testdata/modifiers
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$modifiers/definitions" -tree 8d606bb3910bba4da624c9efce25fec05ecd87b7 \
  -validate -fixtures "$modifiers/cases.json"
```

The seven synthetic cases passed across two project-authored definitions, with hand-derived normalized Releases. The Plover JSON cases exercise `count` below one before an invalid row, `missingAttributeEqualsNoResults`, `andmatch` with a dropped one-term title and an ID search left unfiltered, JSON boolean and wildcard case blocks, optional fields with defaults read from earlier `.Result` values, a `null` value and a seeder count trimmed from a string. The Wren HTML cases exercise `after: 1` pairs, `andmatch` with a common word, `strdump`, case blocks keyed by selectors with a `*` fallback, number defaults, a blank default that leaves a field unset, a blank filtered value replaced by its default, and an empty listing. The report SHA-256 is `a9f1b6e0a0df0ab08f9e4222011afa4994671d10a9eefc874fc87e95d4042b02`. Unit tests cover the unsupported diagnostics for both formats, case ordering and precedence over `attribute`, defaults bypassing filters, incomplete `after` groups, count parsing, the andmatch term rules and the same cases in recorded mode. No real indexer responses were recorded or fetched for this lane.

## Size and date fields

The extractor converts the `size` and `date` fields as Prowlarr's `CardigannParser.ParseFields` does at [v3.1.0.5799](https://github.com/Prowlarr/Prowlarr/releases/tag/v3.1.0.5799), after filters and the default. `.Result.size` then holds the byte count and `.Result.date` the date in Prowlarr's `ddd, dd MMM yyyy HH':'mm':'ss z` pattern, such as `Thu, 24 Dec 2026 07:05:00 +0`. Prowlarr reads the host's local time zone; the extractor treats it as UTC, so every date is UTC and the pattern's offset is `+0`. A value that Prowlarr rejects with an exception fails the field: an optional field is unset without its default, a required HTML field skips the row, and a required JSON field fails the case with `invalid-field`, because Cardigann fails the response. Values outside the subsets below fail the case with `unsupported-size` or `unsupported-date` rather than guessing at the result.

Size follows `ParseUtil.GetBytes`. The letters of the value, with lowercase `i` removed and then lowercased, select KB, MB, GB or TB by substring, in that order, as powers of 1,024; other units read as bytes. The number keeps digits, dots and commas, reads commas as dots and keeps only the last dot, so `1,234,567` is 1,234 bytes, and a value without digits is 0. The double result is truncated. A value of only dots throws. Non-ASCII values and results of 2^63 bytes or more are unsupported.

Date follows `DateTimeUtil.FromUnknown` on the trimmed value, which must be ASCII:

- Prowlarr's pattern above, parsed exactly with a 1- or 2-digit offset.
- Up to 19 ASCII digits as Unix seconds, through 9999-12-31.
- Any value containing `now`, in any case, is the current time. This includes `unknown`.
- A value with `ago` at the start of a word, as `\bago` matches, goes through `timeago` below.
- `today`, `yesterday` and `tomorrow`, and `<weekday> at`, as in Prowlarr's expressions, followed by nothing or `H:mm[:ss]`. A weekday walks back to its most recent occurrence, including today. Other time text would go through `DateTime.Parse` and is unsupported.
- A leading `M-d` gains the current year.
- Of the `DateTimeRoutines` fuzzy fallback, only values that start with `yyyy-M-d` are supported, for valid dates in years 1000 to 9999. A following time follows TryParseTime's pattern and backtracking, and zones and offsets are ignored, as described in [Recording fixtures](#recording-fixtures). Other date forms are unsupported, and so is a value that a dd/mm/yy form could match. A value without digits throws.

Field filters:

- `dateparse` and `timeparse` take one literal layout. A layout that contains `y`, `h` or `d` in any case is first tried as a .NET format; then the layout is converted from Go to .NET with Prowlarr's ordered replacements and tried. A parsed value becomes the pattern above. A value that neither parses is left unchanged, untrimmed. Parsing follows .NET's `ParseExact` with the invariant culture: `y` (two-digit years up to 2049), `yy`, `yyyy`, `M` to `MMMM`, `d` to `dddd` (a weekday must match the date), `H`, `HH`, `h`, `hh`, `m`, `mm`, `s`, `ss`, `f` to `fffffff`, `tt`, `z`, `zz` and `zzz` (offsets up to 14 hours), quoted and escaped literals and `%`. Missing date parts come from the current date as in `CheckDefaultDateTime`. Layouts with `F`, `t`, `g`, `K`, a repeated field, one character or the word `GMT` fail with `unsupported-date-layout`. Lowercase `am` and `pm` for `tt`, a missing year with an offset, and non-ASCII values are unsupported.
- `timeago` and `reltime` follow `DateTimeUtil.FromTimeAgo`: a value containing `now` is the current time; otherwise commas and the substrings `ago` and `and` are removed and each number and unit pair is subtracted from the current time. Numbers are single-precision, as .NET `float`, and units match by Prowlarr's substring rules: seconds, minutes, hours, days, weeks, 30-day months and 365-day years. Each part is truncated to 100 ns ticks. An unknown unit, a malformed number or a date before year 1 throws. Values are ASCII and hold at most 64 parts.
- `fuzzytime` applies the date subset above.

Arguments of `timeago`, `reltime` and `fuzzytime` are ignored, as in Prowlarr. A templated `dateparse` layout fails with `unsupported-filter`.

Relative dates read the case's `Now` field, an RFC 3339 time truncated to 100 ns ticks. A case that needs the current time without `Now` fails with `date-clock`. The extractor never reads the system clock for dates.

Run the synthetic date lane from Bonnyread's root:

```fish
set dates internal/acquisition/cardigann/engine/testdata/dates
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$dates/definitions" -tree 8c03e5e0dd42c32a34ce86a5c80e09a67a20e2c7 \
  -validate -fixtures "$dates/cases.json"
```

The four synthetic cases passed across two project-authored definitions, with Releases derived by hand. The Finch JSON cases exercise GB, MiB, KB and TB sizes, a comma-grouped size, a JSON number size, `N/A` as zero, a Unix timestamp, `timeago` over hours and minutes, `today` with a time, `yesterday`, a weekday, a missing year and a numeric date through `fuzzytime`. Titles render `.Result.size` and `.Result.date`. The Linnet HTML cases exercise a Go `dateparse` layout, a .NET layout with an offset, a failed `dateparse` left unchanged for the date field, `Today,` with a time, `unknown` read as now, a required date that throws and skips its row, a blank size and `ago`. Both definitions have an empty response case without a clock. The report SHA-256 is `9cd303c80ee450b51adff9749b3eeda9da28fa93856bdc442016062dcb62b152`. Unit tests cover the size, date, time-ago and exact-format subsets, the Go layout conversion, the filters, unsupported values and layouts, cases without a clock and the same cases in recorded mode.

The golden, HTML, modifier and recorded fixtures previously gave dates in RFC 3339 with offsets, which the previous extractor converted to UTC. Prowlarr's fuzzy fallback reads only the date and clock time of such values and drops the offset, so they now give the same instants as `yyyy-MM-dd HH:mm:ss` in UTC and their expected Releases are unchanged. This changed the recorded fixture tree. No upstream definitions, indexer responses or production data were used.

## JSON arrays and parent selectors

The extractor follows `CardigannParser` and `CardigannBase.HandleJsonSelector` in Prowlarr [v3.1.0.5799](https://github.com/Prowlarr/Prowlarr/blob/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Indexers/Definitions/Cardigann/CardigannParser.cs#L129-L171). A text search of the pinned feed finds `multiple: true` with `attribute` in two definition files and selectors starting with `..` in three.

Rows block (JSON):

- `attribute` is a dotted path read from each rows array element. Its value replaces the element as the object that field selectors read. A missing attribute, including a path through a non-object, skips the element under `missingAttributeEqualsNoResults: true` and otherwise fails the case with `rows-attribute`, as Prowlarr fails the response. A JSON `null` attribute is present, so it is not skipped.
- Without `multiple`, the selection must be an object. With `multiple: true`, it must be an array of objects, each read as a row in order, or an empty object, which yields no rows, as `JContainer.Values<JObject>()` converts each child. Arrays, scalars and non-empty objects in the wrong place fail with `invalid-row`. A `null` selection or array item, which Prowlarr reads as a null row, fails with `unsupported-json-row`. `multiple` without `attribute` expands the element itself. Expanded rows count toward the 1,024 row limit.

Field selectors (JSON):

- Leading dots are trimmed, as Cardigann's `TrimStart('.')` does. A selector starting with `..` reads the rows array element instead of the `attribute` selection, as the parent selector does; without `attribute` both are the same object. `rows.count` always reads the whole document. A selector that is empty after trimming fails with `unsupported-field`.
- A selected array is joined with commas, as `string.Join(",", JArray)` does through `JValue.ToString()`, before trimming, case blocks and filters. Strings are kept as is, booleans read as `True` and `False`, `null` items as empty text and integers within 64 bits in canonical form. An empty array is empty text, so an optional field uses its default. Nested arrays or objects, which Newtonsoft renders as indented JSON, other numbers, which it formats as culture-dependent doubles, and strings that its default `DateParseHandling` may read as dates (19 to 40 characters with a leading digit and `T` at index 10, or a `/Date(` prefix) fail with `unsupported-json-array`. Arrays hold at most 256 items and the joined value at most 32 KiB; larger values fail with `response-limit`.

Run the synthetic JSON array lane from Bonnyread's root:

```fish
set arrays internal/acquisition/cardigann/engine/testdata/jsonarrays
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$arrays/definitions" -tree 39182a4c2ae6576c0385c907d2a615cd78862b04 \
  -validate -fixtures "$arrays/cases.json"
```

The four synthetic cases passed across two project-authored definitions, with hand-derived normalized Releases. The Sedge cases exercise `attribute` with `multiple`, two rows from one element that share its parent values, `..` and `...` parent selectors, a `.` selector, an element without the attribute skipped under `missingAttributeEqualsNoResults`, an empty array and an empty object that yield no rows, a tag array of strings, `null`, a boolean and an integer joined and then filtered, an optional array that is absent, and an empty response. The Tern cases exercise `attribute` without `multiple`, a parent `count` selector, a case block keyed by a joined integer array, a seeder array reduced by a `regexp`, an empty label array treated as blank, a missing optional array and a zero count before a rows value that is not an array. The report SHA-256 is `0fd2a4f79db46ac199242263c417a267e36bcb9b2bd8efe552d686dedd179a88`. Unit tests cover the join subset and its limits, selector syntax, missing, `null` and mistyped attributes, row expansion limits, HTML rows that still reject `attribute` and `multiple`, and the same cases in recorded mode. JSON scalar strings are still read verbatim: Newtonsoft's date parsing of date-like scalar strings, and its double formatting of non-integer scalar numbers, are not modelled. The `:has` and `:not` JSON row selector filters remain unsupported. No real indexer responses were recorded or fetched for this lane.

## Recorded extraction blockers

Add `-blockers` to inventory, for each decoded definition, the constructs that make every recorded case fail with a fixed code whatever response is supplied. The mode needs no fixtures. It runs the recorded extractor's compile steps for each search path's response format: search inputs, the response block, preprocessing, the rows block and rows selector, and each field's name, selector block, selectors and filters. It also lists brace candidates that do not compile. Unlike the extractor, which stops at the first failure, it continues past each blocker and reports all of them.

```fish
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -blockers -dir "$dir" -tree "$tree" > "$scratch/blockers.json"
jq '.Blockers | {Definitions, Ready, Rejected, SoleKind}' "$scratch/blockers.json"
jq -r '.Blockers.DefinitionsByDetail | to_entries | sort_by(-.value)[] | "\(.value)\t\(.key)"' "$scratch/blockers.json"
```

Each definition's `Blockers` has `Ready` (no static blocker remains), path counts by format, `Count`, and up to 32 blockers in source order. Each blocker has a source line and column, a fixed failure code (`Kind`) and an optional fixed `Detail` label. The labels name a Cardigann filter, a v11 release field, a selector-block key, a field-name modifier, a CSS pseudo-class or selector feature, a JSON selector feature, or an input value type. Names outside these fixed vocabularies read as `other`, so the report never contains definition text. The top-level `Blockers` summary counts definitions that are `Ready` or `Rejected` (YAML decoding failed). It also counts distinct definitions per kind and per `kind:detail` label, and in `SoleKind` and `SoleDetail` the definitions whose blockers all share a single kind or label. Fixing that one kind or label would leave those definitions `Ready`. `Ready` is a necessary condition for a recorded pass, not a sufficient one, because response-dependent failures remain possible. The mode exits 1 only for rejected YAML.

At the pin, 553 definitions decode and none is `Ready`. The four rejected YAML documents are listed above. Definitions blocked per kind, before and after the `querystring` filter below. [Release fields and numeric inputs](#release-fields-and-numeric-inputs) has the later measurement.

| Kind | Before | After |
| --- | ---: | ---: |
| `unsupported-fields` (release fields outside the extractor's subset) | 526 | 526 |
| `unsupported-input` (non-string input values) | 429 | 429 |
| `unsupported-selector` | 345 | 345 |
| `unsupported-filter` | 453 | 295 |
| `unsupported-response` (21 XML, 4 other) | 25 | 25 |
| `unsupported-rows` | 10 | 10 |
| `unsupported-field` | 4 | 4 |
| `unsupported-rows-dateheaders` | 3 | 3 |
| `search-path` | 2 | 2 |
| `template-compile` | 1 | 1 |
| `unsupported-field-modifier` | 1 | 1 |
| Total blockers | 6,764 | 6,507 |

The largest labels after this change are the `downloadvolumefactor` (524 definitions), `uploadvolumefactor` (523), `grabs` (431), `description` (332), `poster` (310), `minimumseedtime` (265), `minimumratio` (251) and `imdbid` (203) fields; numeric input values (429); the `:has` pseudo-class (278); and the `append` (201) and `replace` (87) filters. Before this change, `querystring` blocked 254 definitions at 263 locations. Only 14 definitions have blockers that all share one kind: `unsupported-fields` (10), `unsupported-response` (2) and `search-path` (2). Recorded coverage therefore depends on release field coverage first. A blocker field hides later filters in that field, so totals for later filters can rise as earlier ones are supported. The blocker report SHA-256 is `38054c384cb3747ff063149f334ef8b6fc01ec7828496a2c3a2a2d6e45d6d3ce`; with `querystring` disabled it was `36a8519d7ea07c3e179d5c1089638ded6870cbd1bd060469a5b823ae5040bb49`. The compile, render and validation report hashes above are unchanged.

## Query string filter

The `querystring` field filter follows `ParseUtil.GetArgumentFromQueryString` in Prowlarr [v3.1.0.5799](https://github.com/Prowlarr/Prowlarr/blob/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Parser/ParseUtil.cs#L122-L133) and ASP.NET Core's `QueryHelpers.ParseQuery`. The argument is one literal string scalar of at most 1 KiB and is not rendered as a template. The filter takes the text after the first `?` and before the next `#`, skips one more leading `?`, splits on `&` and ignores empty segments. A segment without `=` has an empty value. Names and values replace `+` with a space and then decode `%XX` escapes as UTF-8, keeping any other `%`, as `Uri.UnescapeDataString` does. The first value of the first matching name is returned. Names match ignoring ASCII case, as `OrdinalIgnoreCase` does.

A value without `?`, or without the parameter, throws, as `IndexOutOfRangeException` and `KeyNotFoundException` do in Prowlarr. Under the existing field rules, an optional field is then unset without its default, a required HTML field skips the row, and a required JSON field fails the case with `invalid-field`. A parameter present with an empty value is blank, so an optional field uses its default. Escapes anywhere in the query that decode to invalid UTF-8 fail the case with `unsupported-querystring`, because .NET keeps them partly escaped. So do names that match the argument only through non-ASCII case mapping, which depends on .NET's casing table. List, number or missing arguments fail with `unsupported-filter`.

Run the synthetic lane from Bonnyread's root:

```fish
set qs internal/acquisition/cardigann/engine/testdata/querystring
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$qs/definitions" -tree 4450327f67ae4dcbb8a5e2c95987c4d99a67330d \
  -validate -fixtures "$qs/cases.json"
```

The four synthetic cases passed across two project-authored definitions, with hand-derived Releases whose keys were computed separately. The Ouzel HTML cases cover:

- category and ID lookups with a fragment, a repeated name, uppercase and lowercase names, a leading `?` and a segment without `=`
- a `%37` seeder escape
- an optional seeder parameter with an empty value that falls back to its default
- a download URL without a query, which leaves the optional seeder unset without its default
- an empty table

The Pipit JSON cases cover:

- an encoded `category%5B0%5D` name whose first value wins
- an unencoded `category[0]` name before a fragment
- a magnet `xt` value reduced by a chained `re_replace`
- an absent optional magnet
- a magnet without a query, which leaves the optional field unset
- an empty response

Both definitions are `Ready` under `-blockers`. The report SHA-256 is `1b98156ebe72ac5bb4ca7f8178a2ebe46f8dcb684c1e3cf25664cd7b0c660f14`. Unit tests cover:

- the parsing and decoding rules, and required JSON values without a query or the parameter
- undecodable escapes in the selected or a later segment, and non-ASCII name folding
- argument shapes and template text read literally
- chaining, defaults, and blank titles that drop their row
- the same cases in recorded mode
- the blocker inventory: its labels, sole-kind counts, detail cap, determinism and redaction of definition text

No real indexer responses were recorded or fetched for this lane.

## Release fields and numeric inputs

Field names follow `CardigannParser.ParseFields` in Prowlarr [v3.1.0.5799](https://github.com/Prowlarr/Prowlarr/blob/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Indexers/Definitions/Cardigann/CardigannParser.cs#L442-L703). A name outside its switch only binds `.Result`, as its default case does. So `title_raw` or `date_full` is an intermediate, like an underscore-prefixed name. `comments` is handled by `ParseFields` but not converted here, so it still fails with `unsupported-fields`. `magnet` and `categorydesc` are converted as [below](#xml-responses-categorydesc-magnet-and-noresultsmessage). Field-name modifiers such as `description|append` still fail with `unsupported-field-modifier`. The keys in `CardigannBase.OptionalFields` are optional without `optional: true`, and so use their `default`: `imdb`, `imdbid`, `tmdbid`, `rageid`, `tvdbid`, `tvmazeid`, `traktid`, `doubanid`, `poster`, `banner`, `description` and `genre`.

Conversions run after filters and the default, as `ParseFields` does. Each converted value is stored as a Release attribute under its Torznab name, and `.Result` holds Prowlarr's string form of the value:

| Fields | Conversion | Attribute | `.Result` |
| --- | --- | --- | --- |
| `grabs`, `files`, `year` | `ParseUtil.CoerceInt` | integer | integer |
| `minimumseedtime` | `ParseUtil.CoerceLong` | integer | integer |
| `downloadvolumefactor`, `uploadvolumefactor`, `minimumratio` | `ParseUtil.CoerceDouble` | shortest decimal, no exponent | .NET `Double.ToString()` |
| `imdb`, `imdbid` (both `imdbid`), `tmdbid`, `rageid`, `tvdbid`, `tvmazeid`, `traktid`, `doubanid` | `GetLongFromString`, then an unchecked `(int)` cast | integer, absent when zero | integer |
| `poster` | resolved against the response URL when not blank | HTTP(S) URL | URL |
| `genre` | split, trimmed, deduplicated, `_` read as a space | joined with `, ` when non-empty | joined |
| `description`, `infohash`, `author`, `booktitle`, `publisher`, `artist`, `album`, `label`, `track` | none | text, when not blank | text |

`NormalizeNumber` keeps ASCII digits, `.` and `,`. A non-ASCII decimal digit in the Basic Multilingual Plane is also kept by `char.IsDigit`, and the invariant-culture parse then throws. For integers, a value holding both `,` and `.` is parsed as is; otherwise `.` becomes `,` and an empty value is 0. The parse follows `NumberStyles.Any`: `,` is a group separator after the first digit and before the decimal point, one `.` is the decimal point, and nonzero fractional digits or values outside the type throw. So `1,204` is 1,204, `2.5k` is 25 and `1,000.5` throws. For doubles, `,` becomes `.`, only the last `.` is kept and an empty value is 0. `.` throws. A value that overflows to infinity, which .NET formats with a culture-specific symbol, fails with `unsupported-number`. `Double.ToString()` uses the shortest round-trip digits, in scientific notation (`1E-05`, `1E+17`) when the decimal scale exceeds max(17, digit count) or is below -3. That is the .NET 10 rule, and Prowlarr v3.1.0.5799's `global.json` pins SDK 10.0.404. As with dates, the culture is taken as invariant.

A conversion that throws follows the existing field rules. An optional field is unset without its default, a required HTML field skips the row, and a required JSON field fails the case with `invalid-field`. A blank required integer or double field converts to 0, as Prowlarr does. A poster whose URL resolves outside HTTP(S) fails with `unsupported-poster`.

Search inputs are read as `Dictionary<string, string>` in Prowlarr, so YamlDotNet keeps a number or boolean scalar's source text, such as `1`, `1.50`, `0x1F` or `true`. The extractor and the blocker inventory now accept those values verbatim. Null, empty and non-scalar input values still fail with `unsupported-input`.

Pinned blocker inventory, before (#162 head `6bedc91`) and after this change:

| Measurement | Before | After |
| --- | ---: | ---: |
| `Ready` definitions | 0 | 13 |
| `unsupported-fields` | 526 | 53 |
| `unsupported-input` | 429 | 0 |
| `unsupported-filter` | 295 | 458 |
| `unsupported-selector` | 345 | 351 |
| `unsupported-field` | 4 | 77 |
| `unsupported-rows` | 10 | 10 |
| Total blockers | 6,507 | 1,822 |

Filter, selector and field-shape counts rose because field names no longer hide the blocks behind them. Of the ten definitions blocked only by field names, eight are now `Ready`: `acgrip`, `acrossthetasman`, `aussierules`, `bangumi-moe`, `crackingpatching`, `magnetdownload`, `torrentoyunindir` and `xxxclub`. `shanaproject` is now blocked by `replace` filters and `torrentleech` by a `validate` filter. Five other definitions also became `Ready`: `catorrent`, `flood`, `internetarchive`, `musebootlegs` and `skidrowrepack`.

`Ready` is a static result. Recorded coverage of the pinned feed is unchanged at zero, because no reviewed recordings exist. The definitions blocked by a single kind are now 56 by filters, 45 by selectors, 25 by response type, 2 by search paths and 1 by `magnet`. The largest labels are `append` (322), `:has` (280) and `replace` (220). The blocker report SHA-256 is `6c853edf7b6b3f4c1bda0d3afbe8a72564ae108af8c33f3c1a07cc524e20f6c0`. The compile, render and validation report hashes above, and every earlier lane's hash, are unchanged.

Run the synthetic lane from Bonnyread's root:

```fish
set rf internal/acquisition/cardigann/engine/testdata/releasefields
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$rf/definitions" -tree b10886187d56fbb6d767a408483aebd750f514ae \
  -validate -fixtures "$rf/cases.json"
```

The four synthetic cases passed across two project-authored definitions, with Releases derived by hand. Titles render the converted `.Result` values.

The Grebe HTML cases cover:

- number and boolean search inputs
- a named intermediate field
- `1,204` and `2.5k` grabs, and a `3 files` count
- a blank required file count read as 0
- volume factors from selector case blocks
- a trimmed description, a relative poster and an IMDb ID taken from a URL
- duplicate, underscore and blank genres
- implicitly optional fields that are absent
- an empty table

The Smew JSON cases cover:

- a numeric input and a JSON number for grabs
- `1 234` grabs
- a `1,0` ratio and a defaulted upload factor
- `1E-05`, `1E+17` and 17-digit volume factors
- a TMDB ID taken from text, and a zero ID that is omitted
- a year without digits read as 0
- a blank required infohash that is not an attribute
- an absent and a blank implicitly optional description
- an empty response

The report SHA-256 is `74d140abe73af31027b241a7656a63d6286bac5174e3b7a7101e1770d0f9a596`. Unit and failure tests cover:

- integer overflow, nonzero fractions, misplaced separators and non-ASCII digits
- doubles without digits or beyond the double range, and the formatting cutoffs
- ID truncation and wrapping
- genre splitting, poster resolution and non-HTTP posters
- defaults on implicitly optional fields, zero IDs clearing earlier ones, and text attributes
- named and `banner` intermediates
- the remaining unsupported names and modifiers, and number, boolean, null and list inputs
- the same cases in recorded mode

No real indexer responses were recorded or fetched for this lane.

## Append and replace filters

The `append` and `replace` field filters follow `CardigannBase.ApplyFilters` in Prowlarr [v3.1.0.5799](https://github.com/Prowlarr/Prowlarr/blob/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Indexers/Definitions/Cardigann/CardigannBase.cs#L663-L680):

- `replace` takes a two-item list. The first item is matched literally and is never rendered as a template. The second item is the replacement, rendered as a template. The filter then applies ordinal, case-sensitive `String.Replace`: matches are non-overlapping, left to right, and the output is not rescanned. An empty first item makes `String.Replace` throw `ArgumentException` when the filter runs.
- `append` takes one scalar, renders it as a template and adds it to the end of the value.
- Templated arguments read the row's `.Result` values so far and the search values. As in `ApplyGoTemplateText`, an argument without `{{`, or one that is blank, stays literal, so a stray `}}` is kept as text.
- Number and boolean arguments keep their YAML source text, because `Args` is a `dynamic` read by YamlDotNet.
- These argument shapes fail with `unsupported-filter`:
  - a list for `append`
  - a scalar, or a list of other than two items, for `replace`
  - a missing, null or map argument
  - an argument over 8 KiB
- A template argument that does not compile fails with `field-<code>`. One that fails to render, for example past the 32 KiB template output limit, fails with the same code.

Each filter checks the result size before building it. `append` compares the value and rendered lengths. `replace` counts matches without allocating and multiplies the count by the growth per match. A result over 32 KiB fails the case with `filter-regex-limit`, as the regex filters do. Every filter in a chain is checked, so repeated growth cannot compound. An empty first `replace` argument throws under the existing field rules: an optional field is unset without its default, and a required JSON field fails with `invalid-field`.

Pinned blocker inventory, before (#167 head `a8f9bbc`) and after this change:

| Measurement | Before | After |
| --- | ---: | ---: |
| `Ready` definitions | 13 | 42 |
| Definitions with filter blockers | 458 | 132 |
| Total blockers | 1,822 | 1,191 |

Of the 56 definitions whose only blockers were filters, 30 used only `append` and `replace`. 29 of those are now `Ready`: `amigosshare`, `anisource`, `bestcore`, `bigcore`, `bitporn`, `blueroms`, `brasiltracker`, `diablotorrent`, `fappaizuri`, `fappaizuri2fa`, `gay-torrents`, `hdroute`, `hdturk`, `hellashut-api`, `majomparade`, `mixtapetorrent`, `mojblink`, `monikadesign-api`, `mypornclub`, `ncore`, `rousi-pro`, `seedfile`, `shanaproject`, `sosulki`, `theleachzone-api`, `torrentbd`, `torrentbyte`, `trackerzero` and `ultrabits-api`. `puntotorrent` is now blocked by a complex `:not` selector, which its filter blockers had hidden. The other 26 still use templated `re_replace` replacements, `prepend`, `split`, `trim`, `urlencode`, `validate`, `htmldecode` or `toupper`; `cspt` also has a `:not(:has(...))` selector. Selector counts rose slightly because filter blockers had hidden later selectors in the same fields.

The largest labels now are `:has` (283), `:not` around `:has` (103), JSON index selectors (71), `:nth-last-child` (63), templated `re_replace` (53) and `prepend` (38). `Ready` remains static, and recorded coverage of the pinned feed is still zero. The blocker report SHA-256 is `c65cf90502e7467929195d1014af0e511657c629a950533d14de24729dc23322`. The compile, render and validation report hashes above, and every earlier lane's hash, are unchanged.

Run the synthetic lane from Bonnyread's root:

```fish
set sf internal/acquisition/cardigann/engine/testdata/stringfilters
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$sf/definitions" -tree d242e6ac9abee959079ef8356d515d2e64b19d05 \
  -validate -fixtures "$sf/cases.json"
```

The four synthetic cases passed across two project-authored definitions, with Releases derived by hand.

The Dunlin HTML cases cover:

- an ordered `replace`, templated `append`, `replace` title chain, in which the last step only applies after the earlier ones
- a download path built by two `append` steps from text and an earlier field
- a seeder count with its group separator removed
- category names replaced in turn
- elements that are not rows
- an empty list

The Avocet JSON cases cover:

- a `replace` then templated `append` title chain that reads an optional field's default
- a JSON number download with an appended suffix
- a `replace` whose first argument contains `{{` but stays literal
- an optional field whose empty first argument throws and leaves it unset
- two ordered replacements, `NOGRP` and then `GRP`, that only give the right counts in that order
- an empty response

The report SHA-256 is `ac2a5c7723a17e3361b8f038ee30bb36f78c3701718eab7335b92540ba53c425`. Unit and failure tests cover:

- verbatim number and boolean arguments
- empty append and replacement text
- ordinal, non-overlapping replacement without rescanning
- literal braces, whitespace-only text and keyword templates
- empty first arguments for required and optional fields
- every invalid argument shape and size, and malformed templates
- a templated HTML chain
- appends at and past the limit, chained appends and rendered arguments counting toward the limit
- replacement growth at and past the limit, with at most one allocation on the over-limit path
- shrinking replacements, and render failures past the template output limit
- the fixture order, limit and `.Result` failures with report redaction
- the same cases in recorded mode

No real indexer responses were recorded or fetched for this lane.

## Residual closure

This lane closes the static extraction blockers that the `-blockers` mode reported at `21bb795` for selectors, JSON selectors and field filters, and the four YAML and one template failures. Behaviour was checked against Prowlarr [v3.1.0.5799](https://github.com/Prowlarr/Prowlarr/tree/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Indexers/Definitions/Cardigann), AngleSharp and .NET documentation; the Go is written fresh (ACQ-027).

### YAML and templates

- Definitions decode with `go.yaml.in/yaml/v4` instead of `gopkg.in/yaml.v3`. v4 accepts the YAML 1.2 `\/` escape that `arabtorrents`, `btarg`, `swarmazon-api` and `tormac` use, as YamlDotNet does. For the 553 documents that decoded before, the two libraries produce identical node trees: kind, style, tag, value, line, column and comments.
- Prowlarr rewrites logic functions with a regex in which a variable operand may end in one `)`. The interpreter therefore absorbs one unmatched `)` after a logic operand that ends in a variable. `1337x` writes `(eq .Config.disablesort .False))`, which now renders as its balanced form. A `)` after a string literal, a stray `)` outside a logic function, and one that would close an open group still fail.
- `.DownloadUri.PathAndQuery` renders the escaped absolute path, then `?` and the raw query when present, like .NET `Uri.PathAndQuery`. `arabtorrents` uses it in its download block; it surfaced once the file decoded.

### HTML selectors

- `:has()` takes a relative selector list with a leading descendant, `>`, `+` or `~` combinator, comma lists and nesting. Its leftmost compound is anchored to the subject element, and it searches only the children, subtree or following siblings that the combinators can reach. `:scope` inside `:has` is rejected.
- `:not()` takes a selector list, including complex selectors and nested `:not`.
- `:nth-child`, `:nth-last-child`, `:nth-of-type` and `:nth-last-of-type` take full An+B, `odd` and `even`; `of S` is rejected. `:first-of-type`, `:last-of-type`, `:root`, `:scope` and `:empty` (no element children and no text, comments allowed) are supported. "Of type" compares element name and namespace.
- `[a!=b]` also matches when the attribute is missing. CSS escapes work in identifiers, quoted strings and unquoted `:contains` arguments.
- `:not` and `:has` nest at most 4 deep, and the group (16), compound (16) and 1 KiB limits apply inside arguments. Every visited sibling and subtree node is charged to the 4,194,304-step budget.
- Attribute values are still matched case-sensitively; AngleSharp folds case for some HTML attributes. That divergence predates this lane.

### JSON selectors

- Paths are dotted keys with `[N]` indexes and an optional leading `$`. An out-of-range or wrong-type index reads as missing. Wildcards, `..`, quoted keys, slices and filter expressions are rejected.
- `:has`, `:not` and `:contains` work on field and row selectors. The path ends at the first `:`, an argument ends at the first `)` before `:` or the end, and `:contains` text is literal, quotes included. `:contains` over an object, array or date-like string fails with `unsupported-json-selector`. Selectors are capped at 4 KiB, 16 pseudo-classes and depth 4. Unknown pseudo-classes are rejected rather than ignored.
- A templated JSON rows selector uses base settings and date. See [D38 templated selectors](#d38-templated-selectors) for the rendering and validation rules.

### Field filters

| Filter | Behaviour |
| --- | --- |
| `re_replace` with templates | Only the replacement is rendered, per row. The pattern stays literal. The regex cache, budget and 32 KiB limits apply |
| `prepend` | Rendered like `append` and added in front, with the same size check |
| `split` | First character of the separator. A negative index counts from the end. Out of range throws |
| `trim` | Whitespace without an argument, else the first character of the argument |
| `validate` | Not a regex (ACQ-033). The distinct argument words that also occur in the value, lowercased, in argument order, joined with `, ` |
| `tolower`, `toupper` | Invariant casing |
| `urlencode`, `urldecode` | `WebUtility` rules. Non-ASCII under a non-UTF-8 definition encoding, or invalid UTF-8 after decoding, fails with `unsupported-encoding` |
| `htmldecode` | HTML 4 entity names plus `apos`, only when terminated by `;` |
| `diacritics` | `replace` only: NFD, drop BMP nonspacing marks, NFC |

The `urlencode`, `urldecode` and `htmldecode` rules follow the documented .NET behaviour and have not been compared with .NET output.

### Blocker inventory

Pinned `-blockers` report, before (`21bb795`) and after:

| Measurement | Before | After |
| --- | ---: | ---: |
| Definitions decoded | 553 | 557 |
| `Ready` definitions | 42 | 435 |
| Rejected YAML | 4 | 0 |
| Definitions with selector blockers | 353 | 46 |
| Definitions with filter blockers | 132 | 0 |
| Definitions with JSON field blockers (`unsupported-field`) | 77 | 0 |
| Definitions with JSON row blockers (`unsupported-rows`) | 10 | 0 |
| Definitions with template compile blockers | 1 | 0 |
| Definitions with release field blockers (`unsupported-fields`) | 53 | 54 |

The release field count rose by one because a previously rejected document now decodes.

Remaining labels after the change, as distinct definitions: templated selectors 45, the `categorydesc` field 29, the `magnet` field 25, XML responses 21, other responses 4, `dateheaders` rows 3, search paths 2, the `append` field-name modifier 1, and one selector that chains a type selector after a pseudo-class (`syntax`). The blocker report SHA-256 is `742490e745859067678e3f885ebff689290dc246169d641a4ca08d90dc4f0cfa`. `Ready` is still a static result: no real tracker response was recorded or fetched, so recorded coverage of the pinned feed remains zero.

### Synthetic lanes

Two project-authored lanes were added, so existing lane tree IDs and hashes are unchanged:

- `testdata/selectors` (`osprey.yml`, tree `217b56993db478aa9bcd67c36ec71b9086c6a1a9`) covers the structural pseudo-classes against an HTML page. Its `-validate -fixtures` report SHA-256 is `2ffcadc425bb709b21464545ed2286e1941f025813c564eae7257cf00b70e8aa`.
- `testdata/jsonfilters` (`crake.yml`, tree `247c6920efc2709f824630dc8ab9a306799e4580`) covers JSON indexes and pseudo-classes, templated `re_replace`, `prepend` and the string filters. Its report SHA-256 is `919c11d85976a4f753c1f982c3480a106d96f474dd5942fe620b417378848e27`.

```fish
for lane in selectors:217b56993db478aa9bcd67c36ec71b9086c6a1a9 jsonfilters:247c6920efc2709f824630dc8ab9a306799e4580
    set parts (string split : $lane)
    set d internal/acquisition/cardigann/engine/testdata/$parts[1]
    env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
      -dir "$d/definitions" -tree $parts[2] -validate -fixtures "$d/cases.json"
end
```

## XML responses, `categorydesc`, `magnet` and `noResultsMessage`

The extractor now accepts:

- `response.type: xml`. The body is parsed as XML and rows and fields are selected with the HTML selector subset. Element and attribute names are case-sensitive and named by their local name, so `torznab:attr` is selected as `attr`. A declared charset is honoured when the definition names no other encoding. Malformed XML fails with `response-xml`.
- `response.noResultsMessage`: a body containing the message, or a blank body when the message is empty, yields no Releases.
- `categorydesc`, mapped through the `desc` of `caps.categorymappings`, ignoring case. The golden lanes have no category map, so it assigns nothing there.
- `magnet`, and a magnet link in `download`. A public definition with only an `infohash` gets a magnet built from it.

Search paths are also rendered with every substituted value URL-encoded in the site encoding.

Pinned `-blockers` report, before (`b5076f4`) and after:

| Measurement | Before | After |
| --- | ---: | ---: |
| `Ready` definitions | 435 | 504 |
| XML definitions `Ready` | 0 of 21 | 20 of 21 |
| Total blockers | 148 | 66 |
| Definitions with response blockers | 25 | 0 |
| Definitions with release field blockers (`unsupported-fields`) | 54 | 0 |
| Definitions with selector blockers | 46 | 47 |

The four `other` response blockers were `noResultsMessage`. The extra selector blocker is in an XML definition whose response blocker had hidden it. Remaining labels, as distinct definitions: templated selectors 45, `dateheaders` rows 3, unsupported selector syntax 2, search paths 2 and the `append` field-name modifier 1. The blocker report SHA-256 is `01458e01af9b7a11e626c223c4df79bb39b405afe6309aafadec3d7bd040c437`. The compile and render report hashes are unchanged. `Ready` remains a static result, and recorded coverage of the pinned feed is still zero.

## D38 templated selectors

The selector behaviour was checked against the pinned v11 definitions and the
selector call sites in Prowlarr v3.1.0.5799. The Go implementation is original.

| Selector position | When it renders and which values it reads |
| --- | --- |
| HTML and XML `search.rows.selector` | Once per response, with that request's search values, including settings, keywords, query fields, categories and date |
| JSON `search.rows.selector` | Once per response, with base settings and date. The JSON rows selector does not receive the request's query or row values |
| `search.fields.*.selector` and JSON `search.rows.count.selector` | At selection time. A field also sees `.Result` values from fields already read in its row. The count sees the request values before row extraction |
| Login form selector inputs and download selector blocks | When reading the relevant page, with base settings and date. The download context also supplies `.DownloadUri` |
| Attribute names, `remove`, HTML case keys, JSON case keys, the JSON row `attribute` path, and direct login form, error, test and captcha selectors | Literal. Case *outputs* still accept templates |

Prowlarr also calls its selector-block handler for a login error's message and
for HTML date headers. The engine returns a generic authentication error for a
matched login error and reports `rows.dateheaders` as unsupported.

[Prowlarr search parser](https://github.com/Prowlarr/Prowlarr/blob/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Indexers/Definitions/Cardigann/CardigannParser.cs) ·
[Selector block and JSON rows behaviour](https://github.com/Prowlarr/Prowlarr/blob/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Indexers/Definitions/Cardigann/CardigannBase.cs) ·
[Login and download request generator](https://github.com/Prowlarr/Prowlarr/blob/b0b5774bf3bd594d0fb2dcd151495b5d034920ef/src/NzbDrone.Core/Indexers/Definitions/Cardigann/CardigannRequestGenerator.cs)

A selector without a template is checked when the extraction plan is compiled
and by the static inventory. For a template, the inventory checks template syntax
and smoke-tests JSON rows selectors with all referenced settings unset and set.
At response time, branch text from the definition can supply syntax. Substituted
values bind as literal CSS attribute values, IDs, classes or `:contains` text,
or as JSON `:contains` text. Use conditional branches to choose operators,
combinators, paths or other syntax. A value containing quotes, brackets, a comma
or a backslash retains those characters in the comparison. Bonnyread makes this
distinction because Prowlarr passes rendered text directly to its selector
engine.

A valid selector that matches nothing follows the existing no-match rules.
A rendered blank CSS selector or invalid selector is a redacted definition
error (`invalid-rendered-selector`), including on an optional field. The
empty JSON rows path selects the root array. An empty JSON field selector is
invalid. Prowlarr can catch an invalid field selector while parsing an HTML row
or a JSON count and continue. Bonnyread surfaces that error for the definition.
The selector byte limits (1 KiB CSS, 4 KiB JSON), parser depth and matching
budgets still apply. Template evaluation retains its action, iteration, output
and regex limits, caps any referenced input at 32 KiB, and uses the existing
response filter deadline.

### Pinned results

The golden suite now reports 542 clean of 557, with all four existing recorded
fixtures passing. All 45 entries whose baseline failure was a templated selector
left the expected-failures list. A synthetic table exercises the fetched
`1337x` definition in the same golden run. It checks request building, rows
with and without an uploader setting, a literal uploader value containing
punctuation, a no-match value, and dates. Lowercase AM/PM in a formatted date and
standalone 12-hour times were two small date gaps exposed by this fixture.
Definitions are fetched at test time and the synthetic table is project-authored.

79 of the 81 definitions marked public pass the golden suite. The two remaining
public failures both require an API host separate from the configured site.
OPN-142 requires the host and port to match. The successful `thepiratebay`
recorded extraction covers the response parser independently of that request
restriction.

| Public definition | Cause |
| --- | --- |
| `thepiratebay` | Search and RSS target the configured API domain, `apibay.org` by default, instead of the site's host |
| `yts` | Search and RSS target the configured API domain, `movies-api.accel.li` by default, instead of the site's host |

The other 13 baseline entries are outside the public catalogue.

| Cause | Definitions |
| --- | --- |
| Separate API host | `abnormal-api`, `animetosho-xyz`, `polishtracker-api`, `v3x`, `yggreborn-api` |
| Static inventory expects `search.paths`. These use the legacy singular `search.path` | `Bittorrentfiles`, `houseofdevil` |
| Unsupported `rows.dateheaders` | `boxingtorrents`, `cyclingarchiveclub`, `hdgalaktik` |
| Unsupported selector syntax | `dasunerwartete-api` (unquoted multiword CSS `:contains` argument in an XML response), `puntotorrent` (a type selector chained directly after a pseudo-class) |
| Unsupported `append` field-name modifier | `hdonly-api` |
