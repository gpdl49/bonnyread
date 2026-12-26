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
