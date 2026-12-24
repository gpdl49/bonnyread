# Offline Cardigann v11 coverage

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

The compile command exits 1 after writing its report for the four rejected YAML documents. The render command exits 1 for those documents and the remaining template syntax error.

| Measurement | `c8812db` | `d10f737` (#78 lane) | Current |
| --- | ---: | ---: | ---: |
| Single YAML documents decoded | 553 / 557 | 553 / 557 | 553 / 557 |
| Brace candidates compiled | 990 / 5,150 | 5,117 / 5,150 | 5,149 / 5,150 |
| Rejected brace candidates | 4,160 | 33 | 1 |
| Search input strings compiled | 1,201 / 2,957 | 2,942 / 2,957 | 2,957 / 2,957 |
| Decoded files with zero candidate compiler failures | 25 / 553 | 525 / 553 | 552 / 553 |
| Brace candidates rendered in both synthetic contexts | — | 5,117 / 5,150 | 5,149 / 5,150 |

| Report | SHA-256 |
| --- | --- |
| `c8812db` compile | `12848be5abaa3f4976cce4e4ab0f50b33d59a90b5f3efcb228260873f97dea0c` |
| `d10f737` compile | `2e6c2e803795beb796bb729179abc80b6ba8d1ba434d48ddfc82f0599d0deee6` |
| `d10f737` render | `36443491c54c2405ee3e5ddb518d9b7f90760526da8640176f79ce66c4eeef96` |
| Current compile | `ef8feedb14b4d79897eb5fa36447bd2279580121ee5d7a407f40c4d08c439916` |
| Current render | `f38661f44f31576bcb72ca487aae4c1aa9f2165bdde50258e00cf75dd50f6ed6` |

A brace candidate is a physical YAML string scalar that contains an opening or closing double brace, including map keys. The scan uses decoded scalar values and skips comments and alias references. The denominator can include metadata. `SearchInputs` counts physical string values, including static literals, directly under `search.inputs` or `search.paths[].inputs`. These compiler measurements overlap.

Render mode executes each compiling candidate with an empty context and a deterministic populated context. It counts execution success in those two scenarios, including skipped branches. Expected outputs are asserted independently in the golden lane. The interpreter supports `re_replace` with literal patterns and substitutions, .NET captures, Unicode block normalization, and case-sensitive matching by default. It caps regex input and output at 32 KiB, allows up to 1,024 match calls per replacement, and gives each template render a shared 250 ms regex budget checked between matches, with the platform's 100 ms per-match timeout in production. `.DownloadUri.AbsoluteUri`, `.AbsolutePath`, and `.Query.<key>` use a caller-supplied absolute HTTP(S) URL. Query lookups use the first decoded value.

| Residual definition | Location | Failure |
| --- | --- | --- |
| `1337x.yml` | 188:13 | Template syntax error from an unmatched closing parenthesis |
| `arabtorrents.yml` | YAML decoder line 180 | Unknown escape character |
| `btarg.yml` | YAML decoder line 216 | Unknown escape character |
| `swarmazon-api.yml` | YAML decoder line 82 | Unknown escape character |
| `tormac.yml` | YAML decoder line 119 | Unknown escape character |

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

All 553 decoded definitions at the pin passed schema and filter regex validation with zero warnings. All 1,765 standalone filter regexes (296 `regexp`, 1,469 `re_replace`) compiled and completed the synthetic probe. The other four files failed YAML decoding as listed above. The combined schema and render report exits 1 for those four files and the existing `1337x.yml` template compile error. Its SHA-256 is `d8306caf783414736b5f53df5610ed2f3f78ae68f087b22148c51df0f18bc331`.

## Golden request and Release assertions

Run the self-contained synthetic lane from Bonnyread's root:

```fish
set golden internal/acquisition/cardigann/cmd/v11inventory/testdata/golden
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$golden/definitions" -tree 317b6419626247b0e3849cc9c0226247b5c62fee \
  -validate -fixtures "$golden/cases.json"
```

A local manifest binds its cases to the verified tree. Each key under `Definitions` is a YAML filename. Each case supplies a zero-based search path index (default 0), explicit render values, a response URL and an inline JSON body. The expected raw path, merged input values and ordered normalized Releases are required. An empty expected result is written as `[]`. The report identifies failures by definition, one-based case index and failure code, and returns status 1 for a missing fixture, unsupported extraction or assertion failure.

The five synthetic cases passed across two project-authored definitions. The Lantern cases exercise nested records and category inputs. The Orchard cases exercise top-level arrays, path selection, merged inputs, January year rollover, ordered field filters, case-sensitive Unicode capture, relative URLs and ordered Releases. The mixed response asserts that the row with a mismatched prefix is omitted and the later row survives. A separate nonempty response asserts that a failed capture can leave zero Releases. Both definitions also have an empty response case. The golden report SHA-256 is `cb6e3bb417649684c7b86128f063b1a71e16989b7981fafb47e332f64c0bbc2a`.

The fixture extractor applies literal `regexp` and `re_replace` filters in YAML order after selecting a scalar or rendering field text. Subsequent fields can read the filtered value through `.Result`. A `regexp` returns group 1 of the first match, or empty text if that group is absent. A `re_replace` uses .NET replacement syntax and preserves the input on a non-match. Filter timeouts drop the row, as do filtered titles or download values that are blank. Invalid filter definitions, unsupported filter types and exhausted work or size limits fail the fixture with fixed codes. The extractor caps filter arguments at 8 KiB, chains at 128 filters across all fields, and filter values at 32 KiB. It checks a two-second response deadline between matches, uses the shared default 100 ms match timeout and inherits the wrapper's 1,024 match-call cap per replacement.

The extractor handles dotted object selectors for JSON responses, the bounded HTML selector subset below, the row and selector modifiers described below, a subset of torrent Release fields and HTTP(S) URL resolution. XML responses, the remaining row modifiers, field-name modifiers, dynamic filter replacements, preprocessing, login and download steps remain open. The capture adapter uses the shared wrapper for pattern validation and normalization and exposes timeouts to the offline extractor. A shared capture API with Cardigann timeout metrics remains needed for the live engine.

The pinned upstream measurements above cover schema, compilation and synthetic probes or rendering.

## HTML row and field selectors

A v11 search path without a `response` block is parsed as HTML, as in Cardigann; the v11 schema allows only `json` and `xml` as explicit types. An HTML case supplies its response body as one JSON string. The body is parsed with the HTML5 algorithm of `golang.org/x/net/html`, so unclosed and stray tags are repaired, not rejected. The parsed tree is capped at 131,072 nodes and depth 512, and the existing 1 MiB body and 1,024 row limits apply.

`rows.selector` selects rows in document order. Each field follows Cardigann's HTML selector block. The row itself is used when it matches the field selector, otherwise its first matching descendant, or the row when the field has no selector. `remove` then detaches matching descendants, and the removal persists for later fields of the same row. The value is the `attribute` (ASCII case-insensitive name) or the text content, trimmed of Unicode white space before filters run. A selector or attribute that does not match leaves the field unset, so `.Result.<field>` renders empty. A row without a title or download value is not a Release. HTML fields accept `selector`, `attribute`, `remove`, `text`, `filters` and the `optional`, `default` and `case` modifiers below. Field-name modifiers such as `title|append` fail with `unsupported-field-modifier`.

The selector subset is: type selectors and `*`, `#id`, `.class`, `[attr]` and `[attr=v]`, `~=`, `^=`, `$=` and `*=` with quoted or identifier values; `:first-child`, `:last-child`, `:nth-child(N|odd|even)`, `:not(compound)` and AngleSharp's case-sensitive `:contains("text")`; descendant, `>`, `+` and `~` combinators; and up to 16 comma-separated groups of up to 16 compounds in 1 KiB. Escapes, namespaces, attribute flags, templated selectors, other pseudo-classes and pseudo-elements fail with `unsupported-selector`. Matching charges every compound test and text node to a per-case budget of 4,194,304 steps and fails with `selector-limit` when it runs out. A body that is not one JSON string fails with `response-html`.

Run the synthetic HTML lane from Bonnyread's root:

```fish
set html internal/acquisition/cardigann/cmd/v11inventory/testdata/html
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$html/definitions" -tree 5464bfd8b05496b39d66772f40bda3ba5d44e873 \
  -validate -fixtures "$html/cases.json"
```

The four synthetic cases passed across two project-authored definitions, with hand-derived normalized Releases. The Heron cases exercise a table with a header row excluded by `:not`, `^=` and `$=` attribute selectors, `nth-child` and `last-child` cells, `remove`, attribute values, a `regexp` category and a `re_replace` count, offset dates normalized to UTC, relative and absolute URLs, a row without a download link that is dropped, and an empty table. The Kestrel cases exercise comma-grouped child selectors, `:contains` with `+` and `~`, a field read from the row itself, a text field over an intermediate `.Result`, rows missing a title label or download attribute, nested and outside elements that are not rows, and an empty listing. The report SHA-256 is `5b2d18651a3309bd5f0391fb3fd26e7c21f12c195edb70b472cf96e88b321214`. Unit tests cover malformed markup, unsupported definitions and selectors, body, depth, node, row and selector budget limits, redaction of fixture values from reports, and the same cases in recorded mode.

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

The committed `testdata/recorded` directory (tree `9dec79fd2d5dc30b77fe50ca103c0b188e941a50`) holds synthetic fixtures for the two project-authored golden definitions, built from `cases.json`. All five cases pass and all 11 compiled templates render. The report SHA-256 with `-validate` is `cba2ea436e87be39e0c0d8ec80e60b13f54648db8178b8f4041de6c529bf6c5c`. No responses have been recorded from any indexer, so recorded coverage of the pinned Prowlarr feed is unmeasured. Run against that feed now, every decoded definition would be reported missing. The extractor limits above still apply. Definitions whose search path is XML, or which use selectors outside the HTML subset, row or field-name modifiers outside the subset below, preprocessing, login or download steps, fail with fixed `unsupported-*` codes even when a fixture is supplied. E1.2 and ACQ-035 remain open until reviewed recordings exist and CI runs this lane.

## Row filters and selector modifiers

The extractor follows the v11 schema's `RowsBlock` and `SelectorBlock` at the pin and Prowlarr's `CardigannParser` for the most common modifiers. A text search of the pinned tree finds `case:` keys in 394 definition files, `optional: true` in 335, uncommented `andmatch` row filters in 60, `rows.after` in 13 and `rows.count` in 11.

Field selector blocks, for JSON and HTML:

- `optional: true` makes a field that is missing, fails its case block or is blank after its filters use its `default`. The default is template text, rendered with the row's `.Result` values so far and not filtered. A blank or absent default leaves the field unset. A filter timeout leaves an optional field unset without its default and drops the row for a required field. `default` without `optional: true` is ignored, as in Prowlarr; the schema rejects it in validation mode.
- `case` maps keys to template text, tried in YAML order, and its output replaces the selected value before filters run. HTML keys are selectors in the subset above, matched against the selection or its descendants after `remove`; `case` takes precedence over `attribute`. JSON keys are compared with the untrimmed selected value, and `*` matches any value, including a missing one. A case block without a match leaves an HTML field unset and fails a required JSON field.
- `text`, `default` and case values may be strings or numbers; numbers keep their YAML spelling. A case block holds 1 to 64 entries with distinct non-null scalar keys.
- A missing or `null` JSON value fails a required field with `invalid-field`, because Cardigann fails the whole response, and leaves an optional field unset. Selected JSON values are trimmed of white space before filters, and JSON booleans read as `True` and `False`, as Newtonsoft.Json converts them. JSON arrays and objects still fail with `invalid-field`.

Rows block:

- `filters` accepts `andmatch` and `strdump`, at most 16. Prowlarr ignores the arguments of both, so any scalar or list of scalars is accepted. `strdump` has no effect. `andmatch` drops Releases whose title does not contain the search terms, as Prowlarr's `FilterReleasesByQuery` does: `.Keywords` is split on runs of non-word characters (.NET `\w`), terms of one UTF-16 code unit and the words `and`, `the`, `an` and `of` are dropped, and a title must contain the only term or at least two terms, ignoring case. A search without remaining terms keeps nothing. Blank keywords, or a non-blank `.Query` value for `IMDBID`, `IMDBIDShort`, `TMDBID`, `TVDBID`, `TVRageID`, `TVMazeID`, `TraktID` or `DoubanID`, leave the rows unfiltered. Go lowercasing approximates .NET's invariant-culture comparison, and Releases here have no description, which Prowlarr also searches.
- `after` (HTML, an integer up to 16) appends the child nodes of the following `after` selected rows to each row and drops them. Rows that do not divide into complete groups fail with `rows-after`, as Cardigann fails the response. Zero or a negative value has no effect.
- `count` (JSON) is a selector block evaluated against the whole document before the rows. A value that parses as a 32-bit integer below one yields no Releases, and every runtime failure of the count selector is ignored, as in Prowlarr.
- `missingAttributeEqualsNoResults: true` (JSON) reads a missing or `null` rows value as no Releases.

`dateheaders`, `attribute`, `multiple`, `optional`, `case`, `remove` and `text` in a rows block, `after` in a JSON rows block and `count` or `missingAttributeEqualsNoResults` in an HTML rows block fail with `unsupported-rows-<lowercase key>`. Other rows keys and malformed `after` or boolean values fail with `unsupported-rows`, and other row filters or malformed row filter lists with `unsupported-row-filter`.

Run the synthetic modifier lane from Bonnyread's root:

```fish
set modifiers internal/acquisition/cardigann/cmd/v11inventory/testdata/modifiers
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$modifiers/definitions" -tree 8d606bb3910bba4da624c9efce25fec05ecd87b7 \
  -validate -fixtures "$modifiers/cases.json"
```

The seven synthetic cases passed across two project-authored definitions, with hand-derived normalized Releases. The Plover JSON cases exercise `count` below one before an invalid row, `missingAttributeEqualsNoResults`, `andmatch` with a dropped one-term title and an ID search left unfiltered, JSON boolean and wildcard case blocks, optional fields with defaults read from earlier `.Result` values, a `null` value and a seeder count trimmed from a string. The Wren HTML cases exercise `after: 1` pairs, `andmatch` with a common word, `strdump`, case blocks keyed by selectors with a `*` fallback, number defaults, a blank default that leaves a field unset, a blank filtered value replaced by its default, and an empty listing. The report SHA-256 is `a9f1b6e0a0df0ab08f9e4222011afa4994671d10a9eefc874fc87e95d4042b02`. Unit tests cover the unsupported diagnostics for both formats, case ordering and precedence over `attribute`, defaults bypassing filters, incomplete `after` groups, count parsing, the andmatch term rules and the same cases in recorded mode. No real indexer responses were recorded or fetched for this lane.
