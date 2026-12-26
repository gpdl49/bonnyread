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
- Catalog series carry a TMDb external ID only where one was recorded; until
  ingest stores `tmdb` IDs for series, most series show as not in the library.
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
