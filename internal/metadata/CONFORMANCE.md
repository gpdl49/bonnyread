# Metadata conformance notes

## TMDb discovery (MET-100–MET-102, RDM-006 item 3)

`metadata.Discoverer` (`discover.go`) is implemented by the TMDb client
(`tmdb/discover.go`). It covers trending (this week), popular and upcoming
lists (for series, "upcoming" means on the air in the next seven days),
`/discover/{movie,tv}` with genre, keyword, company, network, year and sort
filters, recommendations, similar titles, person pages (combined credits),
collections, keyword and company search, and network lookup by ID.
`metadata.CachedDiscoverer` caches results in memory on each node in an LRU
of 1,024 entries: lists for 15 minutes, person, collection and network pages
for 6 hours. Nothing is written to disk, errors are not cached, and concurrent
misses for the same key share one call (MET-101). Tests use invented JSON:
`TestDiscoverEndpoints`, `TestCachedDiscovererLifetimes`,
`TestCachedDiscovererSharesConcurrentMisses`.

The staged request contract (`api/openapi/p1-request-discovery.yaml`) adds
`GET /api/v1/discover/lists/{movie,tv}/{list}`,
`GET /api/v1/discover/{movie,tv}` and
`GET /api/v1/discover/{movie,tv}/{tmdbId}/related/{recommendations,similar}`,
each with `discover:read` scoped to its media kind. Results carry TMDb IDs.
Library status per slot comes from joining those IDs through
ExternalID(provider `tmdb`) to Title, TitleSlot and ItemSlot (MET-102). The
status is `none`, `partial` or `complete` coverage of the slot's item slots
(DOM-090, without the released-items refinement), plus whether the slot is
monitored. Status is given only to principals whose `library:read` for the
kind covers every library group. All other principals get
`libraryStatus: withheld`, so the answer does not depend on their scope
(IAM-064); they use the request-target operations instead.
`TestDiscoveryListsOverHTTP` covers this.

Gaps:
- The person, collection, keyword, company and network lookups have no HTTP
  operations yet; the request UI package will add them.
- TV ingest stores each series' TMDb id as ExternalID(`tmdb`, `tv`): the
  requested id, or a TMDb `/find` by TVDB id. Series added before that get
  theirs on their first planned refresh (see "Refresh planner"). A series
  that TMDb does not map to exactly one show stays without a TMDb id and
  shows as not in the library.
- No web discovery UI yet; movie requests are a later package.

## Shared cooldown (MET-083, MET-098 cooldown part)

The TVDB and TMDb clients take a `metadata.Gate` (`gate.go`). Before each
request, including the TVDB login, the client asks the gate to admit it.
While the source cools down, the gate returns `metadata.ThrottledError` and
nothing is sent. A 429 or a 503 response, or any response with a
`Retry-After`, records a cooldown: the `Retry-After` value, else 30 s.
`cooldown.Gate` (`cooldown/cooldown.go`) keeps the cooldown on the global
shared-limiter key `metadata:<source>`. That key has no spacing and no
quotas: per-IP spacing stays in each client's in-memory limiter (MET-080).
On PostgreSQL the cooldown is in `rate_limit_key` and is timed by the
database clock, so every node observes it. SQLite has one node and keeps it
in memory (PLT-132). A cooldown never shortens a running one. The lane of a
call comes from `metadata.WithLane` and defaults to `interactive`. Lane
budgets (MET-082) are not enforced yet, because neither source has a quota.

The `metadata_sources` health check raises `metadata.source_degraded` with
`reason: cooldown` while a source still cools down for more than an hour.
The issue resolves when the cooldown ends. `bonnyread_metadata_cooldowns_total{source}`
counts the cooldowns that were recorded.

Tests: `cooldown.TestGateSharesCooldown` (SQLite, and two PostgreSQL nodes),
`tmdb.TestGateCooldown`, `tvdb.TestGateCooldown` and
`app.TestMetadataSourceCheckReportsLongCooldown`.

## Refresh planner (MET-070–MET-077)

A system schedule (`system:metadata.refresh_plan`, every minute) runs
`planMetadataRefresh` (`internal/app/metadata_refresh.go`). Each run does
three things:

1. **Backfill.** Every active TVDB series without a `metadata_refresh` root
   gets one (`tv_continuing`), with first refreshes spread over 24 h
   (`store.EnsureTVRefreshRoots`).
2. **Change feeds** (`refresh.Planner`, MET-070, MET-071). Each feed is
   polled at most every 15 minutes, in the `change` lane, from
   `change_cursor − 1 h`. The cursor is stored in `metadata_source_states`.
   TVDB `/updates` is read for series and episodes, and an episode change
   marks its series. TMDb `/tv/changes` is joined through ExternalID(`tmdb`,
   `tv`). Matching roots become due now with priority `change`, but never
   before `last_success_at` plus the policy floor (6 h for
   `tv_continuing`). An interactive root keeps its priority, and the cursor
   moves to the poll's start. A missing cursor starts the feed without
   paging. A TMDb cursor older than 14 days is not paged either: every root
   whose series has a TMDb id is spread over the next 24 h. A TVDB cursor
   older than its 90-day window just restarts, because the age-based
   policies cover the gap. A failed poll (no credential, a cooldown or an
   error) keeps the cursor. `bonnyread_metadata_change_feed_polls_total{source,outcome}`
   counts polls.
3. **Enqueue** (MET-074). Due roots are claimed by priority, then
   `next_due_at`, up to the source budget for the next 5 minutes minus the
   roots already enqueued (`enqueued_at` within a 30-minute lease). The
   TVDB budget is 150 roots: an assumed 2 requests/s for background work at
   about three requests per series, with a quarter reserved for interactive
   use. TVDB publishes no limit. A source in cooldown gets no budget. Each
   claim inserts a River job in the same transaction, unique on the key
   `metadata:refresh:<source>:<kind>:<id>`.

The refresh worker (`refresh.TV.Refresh`, MET-075) assembles the TVDB
snapshot and hashes its JSON (`refresh.SnapshotDoc`). If the hash equals the
stored `metadata_doc` hash, only `fetched_at` moves and nothing is written to
the library. Otherwise the worker calls `tvassemble.Refresh`
(`store.RefreshTVSeries`) and stores the new document. The worker then:

- resolves a missing TMDb id (`/find` by TVDB id; it must match exactly one
  show);
- refreshes the TMDb series document in `metadata_doc` with the 180-day hard
  expiry and conditional requests (MET-063, MET-064, MET-068). A 304 moves
  the TMDb clock, because TMDb itself answered. A TMDb failure does not fail
  the root: the terms deadline pulls it in before expiry (MET-065);
- copies anime ids from the enabled `anime_id_maps` datasets onto the series
  (MET-027). Ids are stored as ExternalID(`anidb`/`mal`/`anilist`). An id
  that is the same for every mapped TVDB season goes on the series
  (namespace `series`). Otherwise each season with exactly one id, which no
  other season shares, gets it on the season entity (namespace `season`).
  Ids that the datasets dropped are deleted;
- sets the policy (`tv_ended` when TVDB's status is "Ended", else
  `tv_continuing`) and `next_due_at`, using the MET-072 interval with ±10 %
  jitter, capped at `terms_deadline − 7 d` (MET-073). It then recomputes the
  terms deadline (`store.RefreshTermsDeadline`).

Failures back off. A throttle waits for its `Retry-After`. An auth failure
waits 6 h without retrying the job (MET-091). A catalog conflict waits a day.
Other errors back off from 15 minutes, doubling up to a day.
`bonnyread_metadata_refreshes_total{source,outcome}` counts refreshes.
Refresh writes only through `store.RefreshTVSeries`, which leaves monitored
flags, the series type and other library rows alone (MET-076;
`store.TestRefreshTVSeriesPreservesOtherData`). Adding a series
(`trackTVSeries`) stores its TVDB document, TMDb id, anime ids and refresh
root (MET-077). Manual refresh (`POST /api/v1/tv/series/{id}/refresh`) runs
the same worker in the `interactive` lane.

Tests: `refresh.TestTrackAndRefresh`, `TestBackfill`,
`TestPlannerChangeFeeds` and `TestClaimRespectsBudgetAndPriority` (SQLite
and PostgreSQL); `refresh` policy tests; and
`app.TestMetadataRefreshPlannerAndWorker` (fixture providers).

Gaps:
- Movies have no TMDb refresh worker, so the TMDb movie change feed is not
  polled.
- Upstream deletions and merges only mark the root due; tombstoning
  (MET-057–MET-062) is not implemented.
- The TVDB refresh budget is an estimate. Live rate behaviour is
  unmeasured (OPN-053 is closed on fixtures).
