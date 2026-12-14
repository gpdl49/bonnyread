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
draft corpus. It normalizes documented video and HDR aliases, the five
languages exercised in the corpus, source and modifier tags, and the revision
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
