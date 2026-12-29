# P1 metadata change-feed evidence

The TVDB and TMDb work covers the P1 portion of OPN-053 and RDM-016. Evidence comes from official provider documentation and Go contract tests against synthetic HTTP loopback servers.

_Status (2026-12-27):_ the refresh planner now uses these clients for TV series (`internal/domain/metadata/refresh`, `internal/app/metadata_refresh.go`). Tests use fixture feeds only; neither live feed has been polled. Movies have no refresh path, so the TMDb movie feed is not polled.

## TVDB v4 updates

- The documented `/updates` endpoint accepts an inclusive Unix-second `since`, a record-type filter, and a zero-based page. The server requires a cursor strictly less than 90 days old and rejects future cursors. TVDB recommends leaving a margin for clock skew near the retention limit. [TVDB v4 API reference](https://thetvdb.github.io/v4-api/#/Updates/updates) · [TVDB OpenAPI document](https://thetvdb.github.io/v4-api/swagger.yml)
- The client polls `series`, `seasons`, or `episodes`. It rounds the cursor down to a Unix second and preserves the cursor and type across pages. It uses the page number from `links.next` on the configured origin. Fixtures cover an event at the inclusive boundary, parent-series mapping for episodes, a deletion with a merge target, a valid empty page, and rejection of missing data, missing timestamps, and repeated or skipped pages.
- Fixtures accept a cursor one second inside retention and reject the exact cutoff, a fractional cursor that rounds down to it, a missing cursor, and a future cursor before login or polling. A later-page provider rejection returns an error and an empty batch.

## TMDb v3 change lists

- `/movie/changes` and `/tv/changes` report changed IDs. TMDb documents a default 24-hour lookback, date windows up to 14 days, and pages 1 through 500. [Movie changes](https://developer.themoviedb.org/reference/changes-movie-list) · [TV changes](https://developer.themoviedb.org/reference/changes-tv-list) · [TMDb error codes](https://developer.themoviedb.org/docs/errors)
- The client uses UTC dates on every page of an explicit window. A nonzero polling cursor also gets an elapsed-time check before date conversion. A cursor exactly 14 days old is accepted. An older or future cursor on the same UTC date as the corresponding boundary is rejected locally. The zero cursor uses the provider's default window. The change lists supply no per-ID timestamps, so `ChangedAt` stays zero.
- Fixtures cover both endpoints, UTC date conversion, an empty result, and completion at page 500. A declared 501 pages yields `tmdb.ErrChangeWindow` on page 1. Page mismatches, missing or changing page counts, empty pages in a multi-page response, invalid IDs, and HTTP failures discard the entire batch.

## Refresh fallback

The clients expose a complete batch on success or an error with an empty batch. The caller can use `errors.Is` with the provider's `ErrChangeWindow` to identify local window rejection and TMDb page overflow. For the planner described in MET-070, apply the one-hour overlap before polling and advance the stored cursor only after successfully processing the complete batch. Use the age-based policy in MET-072 when the feed cannot provide a complete poll. The overlap can make the effective TMDb request older than 14 days before the stored cursor itself reaches that age. MET-071 calls for spreading a refresh of all TMDb-dependent roots over the next 24 hours once the stored cursor is older than 14 days. TVDB's documentation calls for refetching tracked records once its retention limit has passed. [Metadata refresh requirements](../spec/08-metadata.md#refresh)

The fixtures exercise the client-side fallback signal. Provider behavior at the exact date and retention edges, time-zone interpretation, and consistency across pages while updates arrive remain unmeasured. The fixtures use invented IDs and credentials and make requests only to loopback HTTP servers.
