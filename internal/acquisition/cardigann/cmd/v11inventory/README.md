# Offline Cardigann template inventory

The P1 primary source is Prowlarr/Indexers, directory `definitions/v11` (ACQ-035/036 and OPN-001). The committed [sizing audit](../../../../../docs/verification/duplication-and-sizing.md) identifies its historical revision by the abbreviation `223d3b12`. This project does not record its full commit or tree ID there. The Prowlarr application submodule is a different repository. Jackett's `src/Jackett.Common/Definitions` at the Bonnyread gitlink `6556904965ddbb894fb897dda85403b17c21f6e8` is a later optional overlay.

Use an immutable local copy of the complete flat directory, including non-YAML files and original Git executable bits. Obtain the expected tree ID independently from the trusted full upstream commit. For example, in an existing complete local upstream repository, `git rev-parse '<full-commit>:definitions/v11'` returns the ID. The caller verifies the repository, commit and path provenance. A digest computed solely from the candidate files provides no such provenance.

From the Bonnyread root with dependencies cached:

```fish
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory -dir /path/to/definitions/v11 -tree "$expected_tree_id"
```

Set `expected_tree_id` to the independently verified 40-hex ID. The scanner verifies the Git tree from the bytes it will inspect and emits JSON only after a complete scan. It accepts up to 2,048 regular files, 1 MiB per file and 64 MiB total. Directories, symlinks, pin mismatches, malformed YAML and multiple documents are errors. The JSON includes filenames and aggregate counts. A successful inventory can include compiler failures.

Each candidate is a physical YAML string scalar containing an opening or closing double brace, including keys. Comments and alias references contribute no candidates. Block scalars and quoted scalars use their decoded values. This deliberately broad denominator can include metadata and exclude static templates. Each candidate is submitted individually to the current Cardigann compiler. Failure classes distinguish syntax, unsupported actions and limits. Marker counts describe recognizable words on rejected scalars and can overlap. They can include supported operations alongside the actual blocker. Sort `FilesByMarker` by descending count to prioritize investigation by number of affected files.

## Pinned v11 measurement

The audit abbreviation resolves to [Prowlarr/Indexers commit 223d3b12ee8504ae5175746c6a2ce95a475e5951](https://github.com/Prowlarr/Indexers/commit/223d3b12ee8504ae5175746c6a2ce95a475e5951). Its [root tree](https://api.github.com/repos/Prowlarr/Indexers/git/trees/a864d999ed2c9ac519e72c038e078959c76e2202?recursive=1) records `definitions/v11` as `5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800`. The scanner independently reproduced that tree ID from the extracted archive.

The default invocation at Bonnyread checkpoint `2e15474` stopped at `arabtorrents.yml` before emitting JSON. With `-report-invalid`, the command records each YAML document rejection by filename, continues scanning the verified tree and exits 1 if any document was rejected. Tree verification, limits and unexpected errors still abort the report.

| Measurement | Result |
| --- | ---: |
| Single YAML documents decoded | 553 / 557 |
| Brace-containing string scalars compiled in decoded documents | 990 / 5,150 |
| Unsupported-action failures among those scalars | 4,160 |
| String values compiled in search input maps | 1,201 / 2,957 |
| Decoded files contributing search input strings | 520 |

The YAML decoder reported an unknown escape in each of `arabtorrents.yml`, `btarg.yml`, `swarmazon-api.yml` and `tormac.yml`. Their scalars are excluded from both compiler measurements.

`SearchInputs` counts physical string values, including static literals, directly under `search.inputs` and `search.paths[].inputs`. These map locations come from `Search` and `SearchPathBlock` in the pinned v11 schema. Keys, numeric and boolean values, and alias references are excluded. This measures a schema-defined subset without validating whole definitions. The two compiler measurements overlap and cannot be added. ACQ-035 fixture rendering and Release assertions remain open.

To reproduce from the Bonnyread root with cached Go dependencies (fish):

```fish
set rev 223d3b12ee8504ae5175746c6a2ce95a475e5951
set tree 5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800
set scratch (mktemp -d)
curl -fsS -o "$scratch/source.tgz" "https://codeload.github.com/Prowlarr/Indexers/tar.gz/$rev"
tar -xzf "$scratch/source.tgz" -C "$scratch" "Indexers-$rev/definitions/v11"
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory -report-invalid -dir "$scratch/Indexers-$rev/definitions/v11" -tree "$tree" > "$scratch/report.json"
# Expected exit status 1 for the four document rejections.
shasum -a 256 "$scratch/report.json"
```

Measured report SHA-256 is `12848be5abaa3f4976cce4e4ab0f50b33d59a90b5f3efcb228260873f97dea0c`.

## Open grammar and validation work

- Search predicates accept a scalar or a scalar compared to a quoted literal. ACQ-030 also calls for value-returning `and` and `or`, broader comparisons, and `.True` / `.False` semantics. Setting and result bindings and the January rule for `.Today.Year` need explicit evaluation contexts.
- Category iteration requires `range`, a current element and scoped loop variables. Current `join` handles only `.Categories`.
- Template `re_replace` requires regexp2, Unicode block normalization and timeout handling under ACQ-033/034. Historical counts that combine filters and template functions cannot rank this function's template impact.
- On the 553 readable files, rejected scalars contain the `.Config` marker in 505 files and the `range` marker in 388. Full ACQ-035 validation additionally requires schema-aware template discovery, representative render contexts, scrubbed HTTP fixtures and assertions on extracted Releases. This command measures compiler acceptance of candidate strings only.
