# Offline Cardigann template inventory

The P1 primary source is Prowlarr/Indexers, directory `definitions/v11` (ACQ-035/036 and OPN-001). The committed [sizing audit](../../../../../docs/verification/duplication-and-sizing.md) identifies its historical revision by the abbreviation `223d3b12`. This project does not record its full commit or tree ID there. The Prowlarr application submodule is a different repository. Jackett's `src/Jackett.Common/Definitions` at the Bonnyread gitlink `6556904965ddbb894fb897dda85403b17c21f6e8` is a later optional overlay.

Use an immutable local copy of the complete flat directory, including non-YAML files and original Git executable bits. Obtain the expected tree ID independently from the trusted full upstream commit. For example, in an existing complete local upstream repository, `git rev-parse '<full-commit>:definitions/v11'` returns the ID. The caller verifies the repository, commit and path provenance. A digest computed solely from the candidate files provides no such provenance.

From the Bonnyread root with dependencies cached:

```fish
env GOPROXY=off GOTOOLCHAIN=local go run ./internal/acquisition/cardigann/cmd/v11inventory -dir /path/to/definitions/v11 -tree "$expected_tree_id"
```

Set `expected_tree_id` to the independently verified 40-hex ID. The scanner verifies the Git tree from the bytes it will inspect and emits JSON only after a complete scan. It accepts up to 2,048 regular files, 1 MiB per file and 64 MiB total. Directories, symlinks, pin mismatches, malformed YAML and multiple documents are errors. The JSON includes filenames and aggregate counts. A successful inventory can include compiler failures.

Each candidate is a physical YAML string scalar containing an opening or closing double brace, including keys. Comments and alias references contribute no candidates. Block scalars and quoted scalars use their decoded values. This deliberately broad denominator can include metadata and exclude static templates. Each candidate is submitted individually to the current Cardigann compiler. Failure classes distinguish syntax, unsupported actions and limits. Marker counts describe recognizable words on rejected scalars and can overlap. They can include supported operations alongside the actual blocker. Sort `FilesByMarker` by descending count to prioritize investigation by number of affected files.

## Open grammar and validation work

- Search predicates accept a scalar or a scalar compared to a quoted literal. ACQ-030 also calls for value-returning `and` and `or`, broader comparisons, and `.True` / `.False` semantics. Setting and result bindings and the January rule for `.Today.Year` need explicit evaluation contexts.
- Category iteration requires `range`, a current element and scoped loop variables. Current `join` handles only `.Categories`.
- Template `re_replace` requires regexp2, Unicode block normalization and timeout handling under ACQ-033/034. Historical counts that combine filters and template functions cannot rank this function's template impact.
- Empirical priority requires the exact pinned tree. Full ACQ-035 validation additionally requires schema-aware template discovery, representative render contexts, scrubbed HTTP fixtures and assertions on extracted Releases. This command measures compiler acceptance of candidate strings only.
