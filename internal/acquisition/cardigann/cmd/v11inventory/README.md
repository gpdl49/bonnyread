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

## Golden request and Release assertions

Run the self-contained synthetic lane from Bonnyread's root:

```fish
set golden internal/acquisition/cardigann/cmd/v11inventory/testdata/golden
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$golden/definitions" -tree 85a3d7c29e3d10ff31e2a2a326fa2fed23e09207 \
  -fixtures "$golden/cases.json"
```

A local manifest binds its cases to the verified tree. Each key under `Definitions` is a YAML filename. Each case supplies a zero-based search path index (default 0), explicit render values, a response URL and an inline JSON body. The expected raw path, merged input values and ordered normalized Releases are required. An empty expected result is written as `[]`. The report identifies failures by definition, one-based case index and failure code, and returns status 1 for a missing fixture, unsupported extraction or assertion failure. The committed synthetic lane covers four cases across two project-authored definitions. The Lantern cases exercise nested JSON records and category inputs. The Orchard cases exercise top-level JSON arrays, path selection, merged inputs, January year rollover, regex normalization of row values, relative download URLs, and ordered multi-row Releases. Both definitions have an explicit empty response case. The golden report SHA-256 is `8f3ad9e453ab9e6e38cba2529c62af66ae7e8dfbc22b3330cbbce2c9e68d282e`.

The fixture extractor covers JSON search responses, dotted object selectors, scalar selected fields and template field text with underscore-prefixed intermediate row values, with HTTP(S) URLs resolved relative to the supplied fixture URL. It handles a subset of torrent Release fields, with integer sizes in bytes, canonical numeric categories and RFC3339 dates. Other formats, selector modifiers, filters, login, download steps, full schema validation and per-definition recorded upstream responses remain open under E1.2 and ACQ-035. The verified v11 tree is used for compiler and render coverage. The Release assertions use the separately pinned project-authored synthetic definition and response fixtures.
