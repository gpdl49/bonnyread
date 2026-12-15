# Dictionarry conformance data

No Dictionarry data is committed to this repository or included in any
build or image. `scripts/fetch-dictionarry` fetches it in CI at the pins below,
checks each file against the SHA-256 values in
`scripts/dictionarry-manifest.json`, and stops on any mismatch (D24). The
`TestDictionarry` lane reads the fetched copy from a temporary directory
outside the worktree. It logs case identifiers and counts only.
`scripts/dictionarry-pending.json` lists case identifiers with Bonnyread's
reasons, but contains no upstream titles, patterns or expectations.

| Source | Repository | Pin | Licence evidence at the pin |
| --- | --- | --- | --- |
| PCD database v2 (`ops/`, `pcd.json`) | https://github.com/Dictionarry-Hub/database | `5be5a53a405c03e570f36b6c5b6a346b6a97ea57` (branch `v2`, 2026-12-15) | `pcd.json` declares `"license": "MIT"` and names the Dictionarry Team as authors. No licence text or copyright notice file was found. |
| PCD schema 1.1.0 (`ops/`, `LICENSE.txt`) | https://github.com/Dictionarry-Hub/schema | `e1c2bd73d7003f254ad135eeefbbed7b47f095b1` (tag `1.1.0`) | `LICENSE.txt`: MIT, copyright 2025 Dictionarry. |
| YAML database v1 (`custom_formats/`, `regex_patterns/`) | https://github.com/Dictionarry-Hub/database | `5ba1f9f163fc9b2aacefe14636f07106802a52d4` (branch `stable`, 2026-04-22) | No licence declaration was found in the tree. This branch is the only Dictionarry source that carries custom-format and pattern tests. |

The database is the default linked database (D9a). The v2 pin has no
`custom_format_tests` rows, so the lane compiles v2 patterns and formats and
takes its tests from v1. This record states what was observed and is not a
legal conclusion. Redistribution, such as a bundled snapshot (PRF-015), needs
the release review of D5 and RDM-020 first. See also
`testdata/release-parser/dictionarry-audit.md` for the earlier audit of pin
`6266304`.

The condition semantics follow Sonarr/Radarr (`CustomFormatCalculationService`,
`SpecificationMatchesGroup`, `LanguageSpecification`, `SizeSpecification`)
and Profilarr's `evaluator.ts` at `7fec444c1dc660b261b72c55a685b9e8f6957ea6`
(AGPL-3.0). They are described in `docs/spec/04-evaluation.md` §3.6. No code
was copied from either project.
