# D8 release parser spike

Choose the documented **Arr cascades on regexp2** fallback for the controlled movie milestone. The hybrid sample lost on measured attribute axes, so passing the two controlled titles does not qualify it under EVL-017. Carry the pinned Arr expectations forward as the acceptance suite for the cascade port. This spike supplies partial evidence for OPN-019. Full corpus parity and the ability to reach 100% remain unverified for both approaches.

[D8](../../docs/decisions.md#d8-release-parser-foundation) · [RDM-004 and RDM-013](../../docs/spec/14-roadmap.md) · [OPN-019 and OPN-111](../../docs/spec/15-open-items.md) · [EVL-014 through EVL-017](../../docs/spec/04-evaluation.md#324-d8-seam-and-spike)

## Reproduce

From the repository root, using Git, Python 3 and Go 1.23 or newer:

```sh
git submodule update --init submodules/sonarr submodules/radarr
cd spike/parser
go test -count=1 ./...
go vet ./...
go mod verify
GOMAXPROCS=1 ./run.sh -repeats 20
```

Use `-misses /tmp/bonnyread-parser-misses.jsonl` to retain field-level disagreements with fixture paths and lines. The runner projects fixture data into temporary JSONL and prints its extraction inventory to stderr. Agreement counts are deterministic for the pinned inputs. Latency is wall-clock per parse, including adaptation to the scored output, with one untimed warmup per case and 20 timed calls. Percentiles use nearest rank. Submodule reads, fixture extraction, comparisons and report writing are outside the timed calls.

The exporter reads Git blobs at the exact Sonarr and Radarr pins. It projects supported NUnit assertions into independently scored fields and expands four separators for each row of the two `OtherSourceQualityParserCases` tables. The inventory's denominator counts inline `[TestCase(` declarations by file. It excludes generated cases, plain tests and assertions the projection cannot express. The fixture references retain the original order within each corpus and the two corpora run Sonarr first.

| Reference | Pin | Inline projected | Generated | Total measured |
|---|---|---:|---:|---:|
| [Sonarr ParserTests](https://github.com/Sonarr/Sonarr/tree/a8a82905e7cebad06a8414d84124cd13899abb89/src/NzbDrone.Core.Test/ParserTests) | `a8a82905e7cebad06a8414d84124cd13899abb89` | 1,222 / 1,608 | 56 | 1,278 |
| [Radarr ParserTests](https://github.com/Radarr/Radarr/tree/c90668a520664ad0c91812cfee57c41928ad2148/src/NzbDrone.Core.Test/ParserTests) | `c90668a520664ad0c91812cfee57c41928ad2148` | 752 / 1,050 | 56 | 808 |

The pinned [autobrr go.mod](https://github.com/autobrr/autobrr/blob/cd78a70bb21b027bd36bdf3c6212710bdc9dd125/go.mod) replaces `github.com/moistari/rls v0.6.0` with [`github.com/autobrr/rls v0.8.1`](https://github.com/autobrr/rls/tree/v0.8.1). This Go module uses the same replacement. The Arr projects carry GPLv3 and the fork and regexp2 carry MIT. The module fetches its dependencies through Go and references the Arr fixtures through their existing submodules. The committed control titles are original. The branch contains no generated reference fixture data, imported patterns, community profiles or third-party artwork.

## What the comparison measures

- **Cascade sample.** A small, original regexp2 numbering cascade plus RE2 preprocessing and attribute rules. The prototype uses 11 RE2 patterns and six regexp2 patterns. Each regexp2 pattern has a 50 ms match timeout. A timeout terminates the measurement.
- **rls.** The fork's stock `ParseString` gives structure and attributes, with explicit normalization of aliases such as `x265` and `HEVC`. The fork uses Go's RE2 engine.
- **Hybrid sample.** The same numbering rules as the cascade sample, paired with the fork's title and attributes. Its local numbering path uses three RE2 helpers and six regexp2 patterns, plus the fork's RE2 internals. This inventory counts local expressions once. The fork builds expressions from tag tables, so this run has no comparable expanded count or whole-hybrid engine share.

Each case contributes at most once to each axis it asserts. Structure combines the projected title, year, numbering, date, pack, movie identifiers and rejection assertions. Revision combines the projected version, repack and REAL assertions. Combined requires every projected assertion in the case to agree. Arrays of episode numbers are compared without regard to order. Language follows the fixture's containment and count assertions when available, and maps Arr Unknown to an empty observed language list. Missing observations fail the corresponding assertion. The report groups Arr suites by their reference kind even when the input looks like another kind.

The comparison covers the mapped assertions and both prototypes' current behavior. It leaves several inputs out of scope, including path-based parsing, fixture-specific preprocessing, detection provenance, subtitle-language parsing and unsupported assertion forms. The extractor reports the missing inline rows per file. The sample cascade has no full Arr parser port, and the hybrid has no shared token span contract. Movie identifiers, hardcoded subtitles and REAL revision still need evidence from an implementation that supplies them. The Arr fixtures here assert quality and language and provide no codec or HDR expectations. The controlled movie exercises both axes locally. Dictionarry custom-format parity was not measured. This spike has no custom-format evaluator or replayed database, so it has no basis to claim an upstream conflict or record an expected difference. The roadmap specifies the phase sequence and provides no numeric runtime budget for this spike.

## Measured results

Run on Linux arm64 (Neoverse-N1), Go 1.25.5, `GOMAXPROCS=1`. Each cell uses passed cases / cases with a projected assertion on that axis. Latency is p50 / p99.

### Sonarr TV

| Metric | Cascade sample | Stock rls | Hybrid sample |
|---|---:|---:|---:|
| Structure | 284/550 51.64% | 201/550 36.55% | 220/550 40.00% |
| Source | 190/316 60.13% | 195/316 61.71% | 195/316 61.71% |
| Resolution | 236/316 74.68% | 233/316 73.73% | 233/316 73.73% |
| Modifier | 299/316 94.62% | 299/316 94.62% | 299/316 94.62% |
| Codec | unmeasured | unmeasured | unmeasured |
| Hdr | unmeasured | unmeasured | unmeasured |
| Language | 35/182 19.23% | 64/182 35.16% | 64/182 35.16% |
| Group | 80/188 42.55% | 57/188 30.32% | 57/188 30.32% |
| Revision | 333/359 92.76% | 334/359 93.04% | 334/359 93.04% |
| Edition | unmeasured | unmeasured | unmeasured |
| Hash | 0/36 0.00% | 35/36 97.22% | 35/36 97.22% |
| Hardcoded subs | unmeasured | unmeasured | unmeasured |
| Combined | 540/1278 42.25% | 497/1278 38.89% | 516/1278 40.38% |
| Latency | 38µs / 117.361µs (n=25560) | 294.441µs / 889.485µs (n=25560) | 307.881µs / 896.725µs (n=25560) |

### Radarr movies

| Metric | Cascade sample | Stock rls | Hybrid sample |
|---|---:|---:|---:|
| Structure | 52/100 52.00% | 57/100 57.00% | 80/100 80.00% |
| Source | 177/301 58.80% | 184/301 61.13% | 184/301 61.13% |
| Resolution | 229/289 79.24% | 219/289 75.78% | 219/289 75.78% |
| Modifier | 23/111 20.72% | 23/111 20.72% | 23/111 20.72% |
| Codec | unmeasured | unmeasured | unmeasured |
| Hdr | unmeasured | unmeasured | unmeasured |
| Language | 32/160 20.00% | 55/160 34.38% | 55/160 34.38% |
| Group | 47/163 28.83% | 74/163 45.40% | 74/163 45.40% |
| Revision | 266/287 92.68% | 262/287 91.29% | 262/287 91.29% |
| Edition | 14/70 20.00% | 30/70 42.86% | 30/70 42.86% |
| Hash | unmeasured | unmeasured | unmeasured |
| Hardcoded subs | 0/8 0.00% | 0/8 0.00% | 0/8 0.00% |
| Combined | 263/808 32.55% | 315/808 38.99% | 338/808 41.83% |
| Latency | 32.24µs / 101.84µs (n=16160) | 274.202µs / 763.484µs (n=16160) | 285.561µs / 820.844µs (n=16160) |

### Original controlled movie

| Metric | Cascade sample | Stock rls | Hybrid sample |
|---|---:|---:|---:|
| Structure | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Source | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Resolution | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Modifier | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Codec | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Hdr | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Language | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Group | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Revision | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Edition | unmeasured | unmeasured | unmeasured |
| Hash | unmeasured | unmeasured | unmeasured |
| Hardcoded subs | unmeasured | unmeasured | unmeasured |
| Combined | 2/2 100.00% | 2/2 100.00% | 2/2 100.00% |
| Latency | 31.56µs / 37.321µs (n=40) | 314.202µs / 468.762µs (n=40) | 315.002µs / 556.803µs (n=40) |

Across the 2,086 Arr cases the cascade sample passed 803 (38.49%), stock rls passed 812 (38.93%) and the hybrid sample passed 854 (40.94%). The hybrid lost on Sonarr resolution (233/316 vs 236/316) and group (57/188 vs 80/188), and on Radarr resolution (219/289 vs 229/289) and revision (262/287 vs 266/287). The higher pooled pass rate therefore fails the per-axis condition in EVL-017.

## Controlled movie scope

The dry run uses one original movie identity, **The Copper Observatory (2024)**, with two synthetic release titles from `control.jsonl`. For the first live slice use one movie slot and an original local profile accepting exactly 1080p WEB-DL. Check title and year against the controlled movie. The 1080p candidate satisfies that quality rule and the 2160p candidate falls outside it. Treat missing or ambiguous identity, source or resolution as ineligible for this slice. These are proposed inputs for first live verification. The harness checks parser output only, and the movie, slot, profile evaluation and live path have yet to be exercised together.
