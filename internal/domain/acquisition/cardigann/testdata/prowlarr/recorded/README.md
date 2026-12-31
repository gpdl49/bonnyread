# Recorded Prowlarr search responses

Recorded fixtures for the golden suite's `-recorded` lane, one `<definition>.json` per covered definition of the pinned Prowlarr/Indexers feed (commit `223d3b12ee8504ae5175746c6a2ce95a475e5951`, `definitions/v11` tree `5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800`). Each fixture pins the definitions tree and the definition's Git blob, so it goes stale when the feed pin moves.

The live captures were recorded on 2026-12-26 (`internetarchive` and `linuxtracker` re-recorded the same day after the date and row fixes) with `cmd/cardigannrecord` from public searches that need no account, and reviewed before commit. Queries were chosen so the results are freely redistributable works (Linux distributions, the CC-BY film *Big Buck Bunny*). The recorder sends no credentials or cookies. It strips scripts, styles, frames, comments, hidden form values and meta tokens from HTML and replaces uploader and user names in JSON with `redacted`. Expected Releases are a snapshot of the offline extractor at recording time.

| Definition | Query | Format | Releases |
| --- | --- | --- | ---: |
| `internetarchive.yml` | `big buck bunny` | JSON (advancedsearch) | 100 |
| `linuxtracker.yml` | `debian`, `ubuntu` | HTML | 25, 25 |
| `thepiratebay.yml` | `big buck bunny` | JSON (apibay) | 22 |
| `nyaasi.yml` | `big buck bunny` | HTML, no results page | 0 |
| `yts.yml` | `Lantern Harbor` | Synthetic JSON (list_movies) | 1 |

The YTS fixture was generated offline with `cmd/cardigannrecord -body`. No YTS response had been recorded for this pin. The fictional movie has an off-site torrent URL and an info hash so the fixture exercises magnet fallback.

See [the v11inventory README](../../../../../../../cmd/v11inventory/README.md#golden-suite-in-ci) for how to record more definitions.
