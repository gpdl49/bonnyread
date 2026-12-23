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

Run the compile command at Bonnyread `c8812db` against the same archive to obtain the baseline. On this pin, the compile command returns status 1 after writing its report due to four YAML decoder rejections. The render command also returns status 1 and includes each failing candidate's location and stage.

| Measurement | `c8812db` | With this change |
| --- | ---: | ---: |
| Single YAML documents decoded | 553 / 557 | 553 / 557 |
| Brace candidates compiled | 990 / 5,150 | 5,117 / 5,150 |
| Rejected brace candidates | 4,160 | 33 |
| Search input strings compiled | 1,201 / 2,957 | 2,942 / 2,957 |
| Decoded files with zero candidate compiler failures | 25 / 553 | 525 / 553 |
| Brace candidates rendered in both synthetic contexts | — | 5,117 / 5,150 |

Report SHA-256 values:

| Report | SHA-256 |
| --- | --- |
| Baseline compile | `12848be5abaa3f4976cce4e4ab0f50b33d59a90b5f3efcb228260873f97dea0c` |
| Current compile | `2e6c2e803795beb796bb729179abc80b6ba8d1ba434d48ddfc82f0599d0deee6` |
| Current render | `36443491c54c2405ee3e5ddb518d9b7f90760526da8640176f79ce66c4eeef96` |

A brace candidate is a physical YAML string scalar that contains an opening or closing double brace, including map keys. The scan uses decoded scalar values and skips comments and alias references. That denominator can include metadata. `SearchInputs` counts physical string values, including static literals, directly under `search.inputs` or `search.paths[].inputs`. These compiler measurements overlap.

The new grammar accepts configuration and prior-result bindings, explicit string booleans, caller-supplied `.Today.Year` with January rollover, scalar comparisons, nested value-returning `and` and `or`, and `range .Categories` with a scoped current element. Before the change, rejected scalars contained the `.Config` marker in 505 files and the `range` marker in 388. Marker counts measure co-occurrence. Render mode executes each compiling brace candidate with an empty context and a deterministic populated context. It counts execution success in those two scenarios, including skipped branches. This is separate from checking expected output in golden fixture cases.

The YAML decoder rejects `arabtorrents.yml`, `btarg.yml`, `swarmazon-api.yml` and `tormac.yml` on unknown escapes. Among the readable definitions, 28 files still have candidate failures. The report contains 32 unsupported actions and one limit failure. Outstanding syntax includes `re_replace` and `.DownloadUri`.

## Golden request and Release assertions

Run the self-contained synthetic lane from Bonnyread's root:

```fish
set golden internal/acquisition/cardigann/cmd/v11inventory/testdata/golden
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory \
  -dir "$golden/definitions" -tree db4309af073f074ddd9c97a0a470450b4ab3f3be \
  -fixtures "$golden/cases.json"
```

A local manifest binds its cases to the verified tree. Each key under `Definitions` is a YAML filename. Each case supplies a zero-based search path index (default 0), explicit render values, a response URL and an inline JSON body. The expected raw path, merged input values and ordered normalized Releases are required. An empty expected result is written as `[]`. The report identifies failures by definition, one-based case index and failure code, and returns status 1 for a missing fixture, unsupported extraction or assertion failure. The committed synthetic lane covers populated and empty JSON responses, path and input output, row field binding, and Release normalization.

The fixture extractor covers JSON search responses, dotted object selectors, scalar selected fields and template field text, with HTTP(S) URLs resolved relative to the supplied fixture URL. It handles a subset of torrent Release fields, with integer sizes in bytes, canonical numeric categories and RFC3339 dates. Other formats, selector modifiers, filters, login, download steps, full schema validation and per-definition upstream response fixtures remain open under E1.2 and ACQ-035. The verified v11 tree is used for compiler and render coverage. The Release assertions use the separately pinned project-authored synthetic definition and response fixtures.
