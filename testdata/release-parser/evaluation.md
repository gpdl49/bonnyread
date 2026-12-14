# Stock rls baseline

Run the optional evaluation module from the repository root:

```sh
cd internal/releaseparser/eval
GOMAXPROCS=1 go run .
```

The command emits one JSON report per corpus, including field-level findings
and latency in nanoseconds. A successful exit means the reports were written.
Use `Report.Conforms()` where conformance must gate execution. The evaluation
module pins the autobrr replacement at `v0.8.1`. The application module has no
dependency on this tooling.

The adapter calls stock `ParseString` and projects observed fields into the
draft corpus. It normalizes documented video and HDR aliases, explicit language-name
aliases to ISO 639-1 and the `Unknown` sentinel, source and modifier tags, and the revision
tags exercised here. It projects one season and one episode when supplied by
stock rls. Stock rls takes a title string, so the adapter does not apply
search-kind hints. Pack semantics, episode ranges, anime absolute numbering,
movie IDs and obfuscation have no dedicated projection in this baseline.

## Measured synthetic run (2026-12-14)

Linux amd64, Intel Xeon E5-2686 v4, Go 1.27.1, `GOMAXPROCS=1`, one warm-up
call and one timed call per case. Timing covers the parser and Go field
projection. With 34 movie and 32 TV samples, p99 is the maximum observed call
for each corpus.

| Metric | Synthetic movie | Synthetic TV |
| --- | ---: | ---: |
| Structure | 28 / 33 | 21 / 32 |
| Source | 31 / 31 | 25 / 25 |
| Resolution | 28 / 28 | 29 / 29 |
| Modifier | 5 / 5 | 2 / 2 |
| Codec | 32 / 32 | 27 / 27 |
| HDR | 4 / 4 | 2 / 2 |
| Language | 6 / 6 | 3 / 3 |
| Group | 32 / 32 | 27 / 31 |
| Revision | 4 / 4 | 5 / 5 |
| Hash | no assertions | 1 / 1 |
| Obfuscated | unsupported (2 assertions) | unsupported (1 assertion) |
| Combined | 27 / 34 | 21 / 32 |
| Parse errors | 0 | 0 |
| Latency p50 / p99 | 427.026 / 673.147 µs | 419.245 / 589.709 µs |

The stock fork uses Go's RE2-style regexp engine. This run did not enumerate
expanded patterns. Dictionarry custom-format agreement is unmeasured: the exact database pin has
zero reference tests after full SQL replay. See the [pinned audit](dictionarry-audit.md). The
synthetic expectations establish agreement with the draft fixtures only.

## Pinned Arr projection (2026-12-14)

The [extraction audit](arr-audit.md) and [provenance](arr-provenance.json)
record the full source pins, license basis, file identities and skipped rows.
The original extractor emits 996 of 1,608 Sonarr inline rows and 545 of 1,034
Radarr rows. Unsupported generators are counted separately. Two fresh exports
produced identical corpus bytes. Upstream inputs and detailed findings stay
outside the repository. [arr-results.json](arr-results.json) records the
aggregate measurement, input hashes, extractor hash, environment and sampling.

After following the extraction commands in the audit, run from the repo root:

```sh
cd internal/releaseparser/eval
GOMAXPROCS=1 go run . \
  -provenance ../../../testdata/release-parser/arr-provenance.json \
  -files /tmp/arr-corpus/sonarr-tv.json,/tmp/arr-corpus/radarr-movie.json
```

| Metric | Sonarr TV projection | Radarr movie projection |
| --- | ---: | ---: |
| Emitted cases | 996 | 545 |
| Structure | 0 / 524 | 32 / 124 |
| Source | 128 / 260 | 127 / 245 |
| Resolution | 185 / 260 | 175 / 237 |
| Modifier | 241 / 256 | 17 / 55 |
| Language | 4 / 9 | 4 / 4 |
| Group | 66 / 204 | 77 / 170 |
| Hash | 35 / 36 | no assertions |
| Hardcoded subs | no assertions | unsupported (4 assertions) |
| Codec / HDR / revision | no projected assertions | no projected assertions |
| Combined | 167 / 996 | 201 / 545 |
| Parse errors / invalid observations | 0 / 0 | 0 / 0 |
| Latency p50 / p99 | 410.213 / 1539.935 µs | 398.475 / 987.543 µs |

These are strict agreements against the supported upstream assertion projection,
not rates over the complete upstream suite. Unprojected assertions do not enter
the denominator; unsupported candidate observations do. The TV structure score
includes 516 absolute-number assertions and 516 season-pack assertions that the
stock adapter cannot project, including known empty lists and false values.
Every structure case has at least one unsupported axis. This score measures the
current adapter's conformance surface and must not be used to select a parser.
The movie projection includes title, year, edition and ID checks. Language
coverage is particularly narrow because upstream membership-only assertions
cannot establish exact language sets. Partial revisions remain unmeasured.

The stock dependency graph routes regex work through Go `regexp`; regexp2 is
unused by this baseline. The expanded compiled-pattern inventory and comparable
RE2/regexp2 shares for cascade and hybrid candidates are still unmeasured.
The nested module's `go.sum` locks the rls artifact; the measurement record also
includes the Go download origin hash and the MIT notice's SHA-256. The pinned
Dictionarry suite has zero CF cases, and its notice record remains unresolved.
No like-for-like cascade or hybrid comparison is claimed by this new run.

## Pending evidence and decisions

- The controlled movie milestone selected the Arr cascade fallback. The
  historical spike compared cascade, stock and hybrid using a partial
  projection of the pinned Arr corpora. The hybrid lost on TV resolution and
  group and on movie resolution and revision under EVL-017.
  [Historical report](https://github.com/gpdl49/bonnyread/blob/6a32ced8c9692aca1b05806374615b05a3ecbfaa/spike/parser/README.md)
- Close OPN-019 with reviewed, attributable Arr projections and like-for-like
  candidate results, including codec and HDR reference agreement where evidence
  is available, Dictionarry custom-format agreement and a comparable pattern
  inventory. The phase schedule in RDM-018 gives no numeric time-box for the
  EVL-016 evaluation. The scope of later media kinds also needs resolution
  between EVL-015 and RDM-013 before claiming full acceptance.
- Review the v1 comparison vocabulary, ordering of title and edition lists and coverage
  before app integration. Future parser work still needs explicit behavior for
  empty and oversized titles, malformed Unicode, regex timeouts and ambiguous
  kind selection. The synthetic baseline makes no P1 implementation selection.
