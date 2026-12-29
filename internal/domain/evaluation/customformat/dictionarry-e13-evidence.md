# E1.3 verification evidence

Run `./scripts/run-dictionarry` with Go, Node 24 and the .NET 8 SDK. The runner fetches and verifies the three pins, builds the parser and driver in a disposable directory, and runs `TestDictionarry`. The checked files and licences are described in [NOTICE.dictionarry.md](NOTICE.dictionarry.md).

| Check | Local result on 2026-12-29 |
| --- | ---: |
| Patterns compiled by each engine | 667 |
| Releases | 1,734 |
| Formats compared per release | 256 |
| Format comparisons | 443,904 |
| Both match | 9,364 |
| Both miss | 434,177 |
| Bonnyread only | 329 |
| Profilarr only | 34 |
| Verified disagreements | 363 |
| Prefilter comparisons with equal result and span | 1,156,578 |

The totals include all 57 movie samples for which Profilarr returned an empty movie-title array. The [comparison report](../../../../docs/verification/dictionarry-disagreements.md) explains the input mapping and checked differences.

A temporary Go overlay flipped the Bonnyread result for release 1 / format 4 and forced agreement for release 221 / format 176. The lane failed with both an unexpected disagreement and a listed disagreement that disappeared. The overlay is disposable.
