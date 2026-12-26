# Recorded Prowlarr search responses

Recorded fixtures for the golden suite's `-recorded` lane, one `<definition>.json` per covered definition of the pinned Prowlarr/Indexers feed (commit `223d3b12ee8504ae5175746c6a2ce95a475e5951`, `definitions/v11` tree `5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800`). Each fixture pins the definitions tree and the definition's Git blob, so it goes stale when the feed pin moves.

They were recorded on 2026-12-26 with `cmd/cardigannrecord` from public searches that need no account, and reviewed before commit. Queries were chosen so the results are freely redistributable works (Linux distributions, the CC-BY film *Big Buck Bunny*). The recorder sends no credentials or cookies. It strips scripts, styles, frames, comments, hidden form values and meta tokens from HTML and replaces uploader and user names in JSON with `redacted`. Expected Releases are a snapshot of the offline extractor at recording time.

| Definition | Query | Format | Releases |
| --- | --- | --- | ---: |
| `linuxtracker.yml` | `debian` | HTML | 25 |
| `thepiratebay.yml` | `big buck bunny` | JSON (apibay) | 22 |
| `nyaasi.yml` | `big buck bunny` | HTML, no results page | 0 |

See [the v11inventory README](../../../cmd/v11inventory/README.md#golden-suite-in-ci) for how to record more definitions.
