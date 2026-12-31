# 15. Open items

This file lists every choice in the specification that is written as a requirement but is not yet confirmed. Each entry carries the question, the proposed default that the rest of the specification uses, the design section it comes from, and the spec files that depend on it. Entries come from three sources, in three number blocks: OPN-001–072 are the Group C items of `docs/design/open-issues.md` §C, numbered in area order (acquisition, downloads, evaluation, identity/API, import, library, metadata/subtitles, profiles, runtime); OPN-101–199 are items the spec writers raised while writing the owning files (§10); OPN-201–299 are findings of the cross-file consistency review that need a product decision (section "Review findings needing a decision", at the end of this file). OPN-073–076 are the review and closure rules (§11). Other files cite an entry as `[OPN-NNN]`. Applies to P1, P2 and P3; each entry states its phase.

## Index

Machine-readable index. Numbers are stable: an entry is never renumbered or reused. A closed entry keeps its row with its outcome (OPN-075).

| ID | Short title | Default |
|---|---|---|
| OPN-001 | Primary Cardigann definition feed | Prowlarr `definitions/v11` from GitHub, pinned by commit; Jackett overlay opt-in, later |
| OPN-002 | Embedded IRC definition baseline | Embed an autobrr IRC baseline (GPL-2.0-or-later); fetch updates at runtime |
| OPN-003 | TrackerAlias map curation | Curated in-repo data file with CI checks against upstream id lists |
| OPN-004 | Indexer budget default values | Backlog share 50%, RSS reserve, interactive reserve 25%, 10 min query memo, 60 min interactive TTL, IRC-healthy RSS ×4; validate in beta |
| OPN-005 | Prowlarr/Jackett/autobrr config importers | Not in P1; later phase |
| OPN-006 | Seed policy and client routing ownership | Download lifecycle owns enforcement and routing; indexer supplies hints |
| OPN-007 | DDL site definitions format | Extend the Cardigann engine with an `article.groups` block |
| OPN-008 | Racing grabs and indexer budgets | Racing grabs count against the same per-indexer budgets |
| OPN-009 | Superseded in-flight download handling | Cancel on public trackers; keep (seed) on private trackers |
| OPN-010 | Partial pack import default | Block import (`import_blocked(partial)`) until the user acts; policy is a setting |
| OPN-011 | Seed obligation mode default | "ratio OR time", populated from definitions where available |
| OPN-012 | Download policy threshold defaults | 1 h metadata, no progress 6 h public / 24 h private, 1 h unregistered, 3 failures/24 h, 2 redownloads/min; tune in beta |
| OPN-013 | Unpackerr watch-folder mode | Dropped |
| OPN-014 | Pushing seed limits to download clients | Off by default |
| OPN-015 | Adopting unmanaged client items | Not in P1: unmanaged items are listed with their path (`GET /api/v1/settings/download-client/unmanaged`) for manual import; adoption follows later |
| OPN-016 | Blocklist entry expiry | Permanent; 30-day expiry for `no_progress` on public torrents |
| OPN-017 | Library slot vs racing rule on one announce | The racing rule skips the announce |
| OPN-018 | Release enrichment contract | Agreed contract between acquisition and evaluation, fixed in the spec |
| OPN-019 | D8 spike attribute-agreement metric | Closed 2026-12-25: per-kind agreement measured on both kinds (runtime agrees on every projected assertion, rls trails); every unprojected Arr row is a reviewed exception; codec/HDR have no upstream reference; cascade fallback stands |
| OPN-020 | Passkey (WebAuthn) login | Later, not v1 |
| OPN-021 | Requester quota default | Closed 2026-12-29 (D41): off by default; an administrator can set limits for everyone or per user |
| OPN-022 | Mandatory TOTP for Owner/Admin | Mandatory unless the server is loopback-only |
| OPN-023 | macOS service mode default | Per-user LaunchAgent; LaunchDaemon `.pkg` for server mode |
| OPN-024 | OIDC back-channel logout | Not in v1 |
| OPN-025 | API key default expiry | 1 year; "never" allowed for service accounts |
| OPN-026 | SSE event replay window | 10 minutes or 50,000 events, whichever retains more |
| OPN-027 | OpenAPI server generator choice | Closed 2026-12-25: oapi-codegen v2.9.0 strict server, with kin-openapi request validation, documented SSE and a generated TypeScript client |
| OPN-028 | Calibre integration role | Downstream target only |
| OPN-029 | Book identification match threshold | 0.30 distance, with the ambiguity margin; validate on fixtures |
| OPN-030 | Auto-add unknown artists/authors on scan | Per-root option, off by default |
| OPN-031 | Audiobookshelf metadata writers | Later phase |
| OPN-032 | EPUB metadata tag writing | Opt-in |
| OPN-033 | Missing-file grace period | 7 days |
| OPN-034 | Hash verification of cross-filesystem copies | On for network roots, off otherwise |
| OPN-035 | Episode-title-required import hold | Keep Sonarr's behaviour (Always / BulkSeasonReleases / Never) with a timeout |
| OPN-036 | Library-import rename default | Keep existing paths |
| OPN-037 | Comic file transforms default | Opt-in |
| OPN-038 | Collected editions satisfying singles | Opt-in per title slot; off by default |
| OPN-039 | Requester availability notification trigger | Notify on "complete"; "caught up" optional |
| OPN-040 | Import-list retraction file deletion | Delete files only for titles added solely by that list |
| OPN-041 | Import-list manual approval | Allowed (`approval=manual`) |
| OPN-042 | Metadata profile filter scope | Filters membership and provider fetches where supported |
| OPN-043 | Follow "new members" cut-off semantics | Fixed `from_date`, default the follow's creation time |
| OPN-044 | Alternate TV episode orderings | After v1; TVDB aired order only |
| OPN-045 | Unknown-title disk auto-add per kind | Available for every kind, off by default |
| OPN-046 | Slot inference on a shared root folder | Infer the slot by profile fit |
| OPN-047 | Specials inclusion scope | `include_specials` per title and per request |
| OPN-048 | IMDb and Rotten Tomatoes ratings | Dropped in v1 |
| OPN-049 | Subtitle profile granularity | One subtitle profile per item, all slots |
| OPN-050 | Subtitles on media upgrade | Drop and re-search downloaded; re-sync uploaded and manual |
| OPN-051 | Default subtitle sync tool | alass |
| OPN-052 | subzero OCR dictionary licence | Check provenance before porting OCR fixes |
| OPN-053 | Metadata change-feed spikes | P1 part closed 2026-12-25: TVDB `/updates` and TMDb `/changes` usable within their windows (fixture contract tests); age-based fallback stays; P2/P3 feeds open |
| OPN-054 | Hardcover OAuth client registration | Project registers one (device grant) |
| OPN-055 | Plug-in ABI payload encoding | JSON in ABI v1 |
| OPN-056 | Upstream deletion of an in-use profile | Detach to a local copy |
| OPN-057 | PCD publishing workflow | Direct push implemented 2026-12-26 (publish job, Local first publish); PR flow later |
| OPN-058 | go-git push from shallow clone | Closed 2026-12-25: go-git v5.19.5 pushes from depth 1; no deepen needed; failed pushes reconciled against the remote tip before a stale restart (D28) |
| OPN-059 | Ebook and audiobook score domains | Separate domains |
| OPN-060 | PCD `minimum_version` handling | Map to a PCD compatibility level |
| OPN-061 | Profilarr user-ops importer | In P1 if cheap |
| OPN-062 | Bundled Dictionarry snapshot | Decided 2026-12-26: network-only for now; no snapshot ships until its licence is verified (RDM-020) |
| OPN-063 | Recyclarr configuration translator | Later |
| OPN-064 | Condition-level rename journaling | Later; aggregate-level only |
| OPN-065 | Plug-in runtime: Extism vs custom ABI | Closed 2026-12-17: custom ABI on wazero; Go guests only in P1 (D27) |
| OPN-066 | Plug-in signing trust root | Admin-managed trust keys |
| OPN-067 | Declarative entity provisioning | Later |
| OPN-068 | Cluster log viewer scope | Per-node ring buffer plus per-job logs |
| OPN-069 | Completed job visibility | 7 days |
| OPN-070 | wazero context-close timeout cost | Closed 2026-12-17: mandatory, about 4.6× on guest loops; hot loops are host functions (D27) |
| OPN-071 | Minimum PostgreSQL version and PgBouncer | PostgreSQL 15; PgBouncer session mode only |
| OPN-072 | SQLite to PostgreSQL `db copy` path | Supported and tested upgrade path |
| OPN-101 | Cardigann regex timeout default | 100 ms per regexp2 match |
| OPN-102 | Invalid file in a new definition set | File stays inactive; indexers keep the last valid body; health warning |
| OPN-103 | Cross-node login/solver single-flight mechanism | Row claim by conditional update (ACQ-120, ACQ-124, PLT-062), 60 s hold, solver keyed `(host, egress)`; cross-file conflict resolved |
| OPN-104 | Shared payload cache storage | In the database, 5 min, keyed by (indexer, release key) |
| OPN-105 | Racing client-side guards placement | Specified with racing mode; placement undecided |
| OPN-106 | Superseded targets on multi-slot downloads | Per-target supersession; abandon only when no pending targets remain |
| OPN-107 | Processing hold failure default | `import_blocked(processing_failed)`, notify, no blocklist |
| OPN-108 | Processing hold timeout default | 6 h, then `import_blocked(processing_timeout)` and notify |
| OPN-109 | Unparseable content reason class | `needs_user`; per-code override allowed |
| OPN-110 | Blocklist matching scope | Global by release identity; scope for display only |
| OPN-111 | D8 spike decision criteria | 100% reachable; `rlshybrid` only if no axis worse; else `cascade` |
| OPN-112 | Season pack upgrade policy location | `All`; per-kind setting with per-TitleSlot override |
| OPN-113 | Delay-profile resolution order | TitleSlot → SlotDefinition → tag-scoped → profile's delay profile → none |
| OPN-114 | Coverage gain weighting | Missing and upgradable Items weigh equally |
| OPN-115 | Coverage selection search budget | 10,000 nodes, then deterministic greedy |
| OPN-116 | Late target attach to an existing download | Attach while `submitting`, `downloading` or `extracting` |
| OPN-117 | Snapshot staleness bound | Generation check at most every 5 s |
| OPN-118 | Request quota units per kind | DOM-070 units (TV seasons, movie 1, music albums, book books, comic volumes); withdrawn and declined requests do not count; IAM-080 aligned |
| OPN-119 | Forward-auth header details | `Remote-User`/`-Groups`/`-Email`/`-Name`; JIT provisioning off |
| OPN-120 | Local OS identity binding for pairing | Confirmed 2026-12-27 (D33): `local_os` link; `allowLocalPairing` on by default |
| OPN-121 | Audio tag library binding | TagLib; binding chosen by spike |
| OPN-122 | Identification ambiguity margins | Distance difference ≤ 0.05; same level for graded matching |
| OPN-123 | Naming negative truncation | Closed 2026-12-14: `:-N` keeps the end and prepends the ellipsis (D23) |
| OPN-124 | Slot name naming token | `{Slot Name}` in the common token set |
| OPN-125 | Recycle bin retention default | 7 days |
| OPN-126 | Merge fold collision rule | Older row survives; union of monitoring; coverage recomputed |
| OPN-127 | Default slot definitions on first boot | One per kind: `tv/HD`, `movie/HD`, `music/Lossless`, `book/Ebook`, `comic/Digital` |
| OPN-128 | Hand-monitored specials without `include_specials` | Grabbable by RSS and interactive search; not missing, not backlog-searched |
| OPN-129 | Auto-unmonitor on delete default | Off |
| OPN-130 | Movie availability delay scope | Global setting, default 0 days |
| OPN-131 | TMDb TV fallback episode-order mapping layer | Closed 2026-12-26 as not needed: TVDB key received 2026-12-21 (D20, "TVDB application"); TVDB stays the TV structure authority |
| OPN-132 | TMDb purge scope for titles and dates | Keep titles, original title, year, release dates |
| OPN-133 | Extension schema repository, naming and licence | Closed 2026-12-26: `gpdl49/bonnyread-pcd`, MIT licence; PCD-style additive repo with `bx_` prefix (user decision) |
| OPN-134 | Portable references in publishable autograb rules | Client binding and exec/webhook conditions local-only; indexers by tag or definition id |
| OPN-135 | Bootstrap config file format and location | Superseded 2026-12-29 (D41): no configuration file in P1; environment variables only |
| OPN-136 | Notification template language | Closed 2026-12-16: logic-less Mustache; email is the first destination after webhooks (D26) |
| OPN-137 | Unauthenticated metrics listener | None; metrics require `metrics:read` |
| OPN-138 | Probe endpoint paths | `/livez`, `/readyz`, unauthenticated, main and admin listeners |
| OPN-139 | Numbering used in TV file names | Canonical (TVDB default-order) numbers; no scene-numbering tokens or option |
| OPN-140 | TV season and specials folders | Separate `SubFolder.Specials` template (default `Specials`); per-TitleSlot `season_folder` switch, default on |
| OPN-141 | Source of the local air date | Store the source's local air date unchanged in `EpisodeInfo.air_date`; never derive it from `release_at` |
| OPN-142 | Cardigann requests to other hosts | Closed 2026-12-31: one extra origin named in the definition, for searches only (D44) |
| OPN-201 | Owner of the credential store for external services | A platform-owned `service_credential` table |
| OPN-202 | Plug-in archive helper limits and captcha solver configuration | 50 MiB uncompressed, 1,000 entries; captcha solver as a platform entity |
| OPN-203 | Owner and schema of the shared item history | One `History` table owned by `02-domain-model.md` |
| OPN-204 | "Why not grabbed" API shape | `GET /api/v1/items/{id}/slots/{slotId}/decisions` |
| OPN-205 | Profile permission names vs the IAM vocabulary | Closed 2026-12-26: `profile:read`, `profile:update`, `profile:execute:publish`, `profile:manage`; Manager administers databases via IAM-071 `profile:*` (user decision) |
| OPN-206 | API id format vs int64 table keys | Opaque string ids in the API; tables keep their key types |
| OPN-207 | `grabbable` predicate | `monitored(i,s)`, ignoring `released`, `include_specials` and `search_hold` |
| OPN-208 | Event naming: Go type names vs notifiable ids | CamelCase Go types; dotted lowercase notifiable ids mapped per area |
| OPN-209 | Signal that reports a search's grabs | Evaluation emits `SearchEvaluated{search_id, grabbed}` |
| OPN-210 | Transmission transport | Closed 2026-12-22, confirmed 2026-12-29 (D40). Keep the native transport for Transmission 4.0.x (RPC v17) only. |
| OPN-211 | Deluge and rTorrent transports | Closed 2026-12-26 (D29), confirmed 2026-12-29 (D40). Keep the native transports for the Deluge 2 Web UI and rTorrent 0.9.8 HTTP XML-RPC. |
| OPN-212 | Deluge daemon identity behind the Web UI | Closed 2026-12-26: accept the gap for P1. A Deluge target is identified by URL and mode, the per-torrent checks stay, the limit is documented, and there is no deployment contract |
| OPN-213 | Rename plans triggered by metadata changes | Closed 2026-12-29 (D41): build it in P1; renames are queued and applied automatically when renaming is on |
| OPN-214 | Whether a PCD preset drives the effective media settings, naming and sizes | Closed 2026-12-27: a one-time apply action per kind copies a preset into Bonnyread's settings; no live link |
| OPN-215 | TheXEM wiring and scene-mapping source for P1 | Closed 2026-12-29 (D38): TVDB numbering only in P1; TheXEM follows after P1 |
| OPN-216 | TV acquisition sources | Closed 2026-12-29 (D38): all in P1 except IRC, anime and scene-numbered series |
| OPN-217 | TV upgrades and season pack parity | Closed 2026-12-29 (D38): both are P1 |
| OPN-218 | NZBFast integration questions Q1–Q13 | Closed 2026-12-29 (D39): the chart, version range and locked downloads change; the rest is confirmed as built |
| OPN-219 | Package structure: specified kernel, domain and kind modules vs the flat layout | Closed 2026-12-29 (D37): restructure now |
| OPN-220 | `ffprobe` for package installs | Closed 2026-12-29 (D35): bundle it when package work resumes after P1 |

## Concepts

- **Open item.** A choice that the specification needs and has written down, but that the user has not confirmed. It has a stable ID `OPN-NNN`.
- **Proposed default.** The value the specification uses until the item is closed. Requirements elsewhere are written with the default and tagged `[OPN-NNN]`.
- **Closure.** The user's confirmation or change of the default. Closure is recorded in this file; a changed default is propagated to every file in the entry's "Used by" list.
- **Spike.** A time-boxed experiment whose result decides the item. Spikes are scheduled in `14-roadmap.md`.

## Requirements

Each entry below is itself a requirement: the bold line states the default as the specification applies it. "Source" uses the design-doc section notation of `open-issues.md` (for example `acq Q1` = `design/acquisition.md` §6.2 Q1).

### 1. Acquisition

**OPN-001** (MUST) Primary Cardigann definition feed. The primary Cardigann feed is the Prowlarr/Indexers repository, `definitions/v11`, fetched from GitHub as a commit tarball and pinned by commit. A Jackett feed is an opt-in overlay that is not delivered in P1.
- Question: is the Jackett overlay (52 differing files, 7 Jackett-only ids) worth supporting, and when? Is `master` `definitions/v11` what `indexers.prowlarr.com` serves?
- Phase: P1 (Prowlarr feed); overlay later.
- Source: design/acquisition.md §3.12, §6.1 I2, §6.2 Q1.
- Used by: 03-acquisition.md, 14-roadmap.md.
- Status (2026-12-26): feeds, fetched sets and bodies are stored in the database (ACQ-039, ACQ-041). A followed feed (the Prowlarr default) resolves `ref` through the GitHub API, then downloads that commit's tarball from `codeload.github.com` through the shared egress (default proxy, else a public-only client), checks the commit in its global header and the Git tree ID of the feed path, validates each file (ACQ-046 without JSON-schema validation) and activates the set in one transaction, keeping the last 3 (ACQ-045, ACQ-050, ACQ-052). `PUT …/{feed}/pin` pins a commit and stops following; `PATCH …/{feed}` enables a feed or follows again; `POST …/refresh` checks now. The hourly system schedule `system:definitions_follow` queues each enabled feed not checked for a day (ACQ-044). Activation applies `replaces` and `legacylinks`; indexers may pin a body by sha256 (ACQ-051, ACQ-053). Removed or invalid definitions keep their last body and raise health warnings (ACQ-048), and `bonnyread_acquisition_definition_set_info` reports the active commits (ACQ-056). The Jackett overlay exists, disabled, with every file gated by the engine. Installations that already had the Prowlarr feed stay pinned until following is switched on. Not delivered: the frozen-schema notice (ACQ-049), a one-step revert other than pinning a retained commit (ACQ-052), custom definitions (ACQ-055) and a UI for feeds and pins. Code: `internal/domain/acquisition/cardigann/feed`, `internal/domain/acquisition/cardigann/definitions`.
- Status (2026-12-25, runtime): indexers accept `driver: cardigann` with a `definitionId` and write-only `settings` (secret values are never returned; the resource lists `settingsSet`). Saving requires a valid stored body and known setting names. Search, RSS and torrent grab run through the engine in `internal/domain/acquisition/cardigann/engine` over the indexer egress (proxy and FlareSolverr as for Torznab). Login methods `post`, `get`, `oneurl`, `cookie` and `form` (with `selectors`, `login.cookies`, non-UTF-8 sites) are implemented with `login.test`, error selectors and one re-login on an expired session; captchas and empty cookie settings return `needs_user`. XML responses, `categorydesc`, `magnet`, `noResultsMessage`, `download.before.pathselector` and URL-escaping of search path values are implemented; `requestDelay` spaces the requests of one engine client; and a response with no results that shows the login form, or after which `login.test` fails, counts as an expired session. Evidence is synthetic sites only; recorded fixtures of real trackers need accounts and are blocked. Not delivered: `requestDelay` across jobs and nodes (the app builds a client per job), templated row and field selectors, `rows.dateheaders` and the `append` field-name modifier. Every request stays on the configured site's host and port [OPN-142].
- Status (2026-12-26, sessions): sessions are stored in `indexer_sessions`, one row per indexer, shared by all nodes and kept across restarts (ACQ-118). The row holds the cookies (each with its stated expiry, else 30 days), the User-Agent, how and when the session was obtained, and a fingerprint of the definition, base URL and settings, so that changing any of them starts a new session. Login is single-flight per indexer through the `internal/platform/claim` row claim with a 60 s hold; a node that waited re-reads the row and uses the holder's session (ACQ-120). An image captcha is stored on the row and sets the indexer's facets to `needs_user`, and no node logs in again while it waits. `GET /api/v1/indexers/{id}/captcha` returns the image and `POST` submits the answer with the stored login form, cookies included. A rejected answer returns 422 `captcha_rejected` and fetches a new captcha; an accepted one stores the session and clears the facets (ACQ-122). Testing a Cardigann indexer logs in and returns 409 `captcha_required` when a captcha waits; the Indexers page shows the captcha and takes the answer. Interactive results drop the `magneturl` attribute (ACQ-062). The session row is never in a sanitised backup. Evidence: app tests against synthetic sites, SQLite only; the PostgreSQL migration is replayed by the migration checks.

**OPN-002** (MUST) Embedded IRC definition baseline. The binary embeds a small baseline of autobrr IRC announce definitions (GPL-2.0-or-later, compatible under D5a) for offline first run and deterministic tests, and fetches newer definitions at runtime; fetched definitions take precedence.
- Question: embed a baseline, or fetch only?
- Phase: P1.
- Source: design/acquisition.md §3.8, §6.2 Q2.
- Used by: 03-acquisition.md, 14-roadmap.md.
- Status (2026-12-26): embedded and fetched. `internal/domain/acquisition/irc/baseline` embeds 8 unmodified autobrr definitions (aither, beyondhd, btn, hdb, ipt, nbl, ptp, torrentleech) from autobrr commit `95d8727` with `NOTICE` (GPL-2.0-or-later, used under GPL-3.0 terms per D5a) and the GPL-2.0 text. `EnsureDefaultFeeds` adds the `autobrr` feed (kind `irc`, `internal/indexer/definitions`, pinned to that commit and tree `c6ab225`); on first boot the baseline is imported as set `embedded:<commit>` and activated (ACQ-043). The `definitions_update` job validates IRC feeds with the IRC validator (strict YAML, Go `regexp` per D1c, templates, and each definition's own `tests:` lines, ACQ-046), verifies the Git tree including the `deprecated/` subdirectory, records tombstones (`reason`, `alias_of`) in the definition meta and keys definitions by autobrr `identifier`; a fetched set supersedes the baseline and ids missing from it fall back to the newest retained valid body (ACQ-048). A daily `definitions.update:autobrr` schedule fetches the pinned commit (ACQ-044 for this feed; following `develop` is not delivered, as for Prowlarr). Not delivered: the GGn/OPS/RED special parsers (music and games, P2), and custom IRC definitions (ACQ-055).
- Status (2026-12-26, runtime): IRC ingest runs on worker nodes (`internal/app/irc.go`). `irc_networks` and `irc_channels` (network → channel → indexer, ACQ-137) hold the networks with secret server, SASL/NickServ and invite-command values that are never returned; indexers gain `ircDefinitionId`, `enableIrc` and write-only `ircSettings` (templates read the Cardigann settings and the IRC settings, ACQ-005). Each enabled network is held under the platform lease `irc:<id>` (ACQ-138) and connects through the network's proxy or the default egress (ACQ-116), optionally via a bouncer. Announces become Releases with keys `sha256("tid:"+torrentId)`, are deduplicated against RSS in `indexer_discovered_releases`, and are queued for the RSS evaluation path in one transaction fenced by the lease token (ACQ-140 to ACQ-142). Connection and channel states set the indexers' `irc` facet, are written to the network row with the holder node, emit `acquisition.irc_state` and drive the ×4 RSS interval and the RSS catch-up on leaving `ok` or a holder change (ACQ-095, ACQ-139, ACQ-144); `bonnyread_acquisition_irc_network_up` and `bonnyread_acquisition_irc_announces_total` are exported, and the `irc_network_disconnected` health issue (after a 5-minute grace; notifiable as a health issue) covers ACQ-110. `GET /api/v1/irc/definitions`, `/api/v1/irc/networks` CRUD and `POST /api/v1/indexers/{id}/announce` (with `dryRun`, ACQ-145) are served, and the web app has an IRC networks panel and IRC fields on the indexer form. Evidence: app tests against the in-process fake IRC server (SQLite); the PostgreSQL migration is replayed by the migration checks. Gaps: the grab commit is fenced by the evaluation job, not by the network lease (ACQ-142 partial; announces reuse the RSS evaluation job rather than an in-process sink, so ACQ-143's async `ReleaseDiscovered` is the evaluation job); `bot_mode` is stored but not sent; RSS records the torrent-id key when the indexer's tracker alias extractors match its GUID or comments link, so RSS and IRC dedupe for aliased trackers only; no live tracker or network has been tested (needs accounts).

**OPN-003** (MUST) TrackerAlias map curation. The `TrackerAlias` map (Cardigann id ↔ IRC identifier ↔ native id) is a data file curated in the bonnyread repository, with CI checks against the upstream Prowlarr and autobrr id lists.
- Question: who maintains the alias map, and how?
- Phase: P1.
- Source: design/acquisition.md §3.3, §6.2 Q3.
- Used by: 03-acquisition.md.
- Status (2026-12-26): `internal/domain/acquisition/irc/trackeralias.yaml` is the curated map (Cardigann id, autobrr identifier, native id, `torrent_id_extractors` with a named `id` group), embedded in the binary. `alias_test.go` checks the file shape and compares the ids with the pinned upstream id lists in `internal/domain/acquisition/irc/testdata/upstream-ids.json` (Prowlarr `definitions/v11` file names at the default pin; autobrr identifiers of IRC definitions at the autobrr pin), refreshed by `go run ./cmd/aliasids`; the check runs in the normal Go test job. Native ids name the tracker for later native drivers and are not checked (no P1 natives exist). The extractors are written from the definitions' URL templates and are not verified against real tracker feeds (needs accounts).

**OPN-004** (SHOULD) Indexer budget default values. Budget defaults are: backlog share 50% of each indexer's query budget; a reserved RSS share; an interactive reserve of 25% of the query budget (no indexer value is specified; it follows the 25% that MET-082 reserves for interactive use of strict metadata budgets, as PLT-130 requires an interactive reserve); a 10-minute query result memo; a 60-minute interactive search-result TTL; RSS interval multiplier ×4 while the indexer's IRC facet is healthy. All are implemented (`internal/domain/acquisition` `DefaultBacklogSharePercent`, `DefaultInteractiveReservePercent`; `internal/app` `indexerQueryMemoTTL`, `indexerSearchTTL`, `ircRSSMultiplier`); the backlog share is per indexer in `limits.backlogSharePercent`, not yet in the API. The values are validated against real private-tracker limits (for example BTN's hourly call limit) before release.
- Question: are these defaults right for real tracker limits?
- Phase: P1.
- Source: design/acquisition.md §3.6, §3.9, §6.2 Q4.
- Used by: 03-acquisition.md, 14-roadmap.md.

**OPN-005** (MUST NOT) Prowlarr/Jackett/autobrr config importers. P1 **MUST NOT** include configuration importers for Prowlarr, Jackett or autobrr (indexers, credentials, IRC networks). If built later, an importer carries the Newznab `100000+` category derivation and the select-index/select-key setting mapping.
- Question: will there be migration importers, and in which phase?
- Phase: later (not P1).
- Source: design/acquisition.md §6.1 I5, §6.2 Q5; open-issues A16.
- Used by: 03-acquisition.md, 14-roadmap.md.

**OPN-006** (MUST) Seed policy and client routing ownership. The download lifecycle enforces seed obligations (including private-tracker safeguards) and makes the download-client routing decision. The indexer supplies a `TorrentPolicy` and an optional download-client pin as hints only.
- Question: does seeding and routing belong to downloads, with indexer hints?
- Phase: P1.
- Source: design/acquisition.md §6.2 Q6, Q7.
- Used by: 03-acquisition.md, 05-downloads.md.

**OPN-007** (MUST) DDL site definitions format. DDL site definitions are written in the Cardigann definition language extended with an `article.groups` block (a release as groups of mirror links). They are project-authored data and **MAY** be embedded.
- Question: extend Cardigann, or a separate DSL? May they be embedded?
- Phase: P3.
- Source: design/acquisition.md §3.14, §6.2 Q8; D11.
- Used by: 03-acquisition.md, 14-roadmap.md.

**OPN-008** (MUST) Racing grabs and indexer budgets. When racing mode exists, racing grabs count against the same per-indexer grab and query budgets as library grabs.
- Question: do racing grabs share per-indexer limits?
- Phase: later phase (racing mode, D16).
- Source: design/acquisition.md §6.2 Q9.
- Used by: 03-acquisition.md, 04-evaluation.md, 14-roadmap.md.

### 2. Downloads

**OPN-009** (MUST) **Closed 2026-12-29** by the user (D41): the proposed default is adopted. Superseded in-flight download handling. When a better release is grabbed for an (item, slot) that has a lower release still downloading, the lower download is cancelled as `abandoned(superseded)` without blocklisting if it is Usenet, DDL or a public torrent; a private-tracker torrent is kept (disposition `keep`) for ratio.
- Status: A better movie or TV release can supersede eligible pending targets while the incumbent is submitting or downloading. A fully replaced Usenet or public torrent download becomes `abandoned(superseded)` without blocklisting; private and privacy-unknown torrents are kept for seeding. Replacing only part of a running TV pack is refused, and published torrent blackhole items cannot be replaced. See `TestSupersessionTVUsenet`, `TestSupersessionMovieTorrents` and `internal/domain/downloads/supersession.go`.
- Question: cancel automatically, and does private vs public matter?
- Phase: P1.
- Source: design/downloads.md §6.2 Q2.
- Used by: 04-evaluation.md, 05-downloads.md.

**OPN-010** (MUST) Partial pack import default. A pack whose files cover only part of its targets goes to `import_blocked(partial)` until the user acts. The policy (including an `accept_partial_after` duration) is exposed as a setting, unset by default.
- Status (2026-12-27): `import_blocked(partial)` is the default; `accept_partial_after` is not implemented (DLD-087).
- Question: block (Sonarr behaviour) or auto-accept after 24 h?
- Phase: P1.
- Source: design/downloads.md §3.9.2, §6.2 Q3.
- Used by: 05-downloads.md.

**OPN-011** (MUST) Seed obligation mode default. The default seed obligation mode is "ratio OR time". A per-indexer `obligation_mode` is supported, and is populated from definition fields (`minimumratio`, `minimumseedtime`) where available.
- Question: which obligation semantics by default; auto-populate from definitions?
- Phase: P1.
- Source: design/downloads.md §3.10, §6.2 Q4.
- Used by: 05-downloads.md.

**OPN-012** (SHOULD) Download policy threshold defaults. Default policy thresholds are: 1 h waiting for metadata; without progress for 6 h (public torrent, minimum progress 50 MB) or 24 h (private torrent); 1 h unregistered; a recurrence guard of 3 failed downloads per (item, slot) in 24 h; at most 2 automatic redownloads per minute. They are tuned against beta telemetry.
- Question: are these defaults right?
- Phase: P1.
- Source: design/downloads.md §3.6, §6.2 Q5.
- Status (2026-12-26): the download policy defaults are seeded by migration as editable `download_policies` rows (1 h metadata, 6 h / 50 MiB public and 24 h private no progress, 1 h unregistered; DLD-059). The search queue applies the recurrence guard of 3 failed downloads per (item, slot) in 24 h with a 7 d exclusion and an acknowledgement (`POST /api/v1/search-queue/acknowledgements`), and quotas of 2 redownload and 10 added dispatches per minute (DLD-113, DLD-115). Untuned.
- Used by: 05-downloads.md, 14-roadmap.md.

**OPN-013** (MUST NOT) Unpackerr watch-folder mode. bonnyread **MUST NOT** provide extraction of arbitrary watch folders not tied to a Download.
- Question: drop Unpackerr's watch-folder mode?
- Phase: P1.
- Source: design/downloads.md §3.8, §6.2 Q6.
- Used by: 05-downloads.md.

**OPN-014** (MUST NOT) Pushing seed limits to download clients. By default bonnyread **MUST NOT** push seed limits to the download client; bonnyread decides when seeding stops. Pushing limits as a safety net is an opt-in per-client setting.
- Question: off (simpler) or on (protects ratio while bonnyread is down)?
- Phase: P1.
- Source: design/downloads.md §3.10, §6.2 Q7.
- Used by: 05-downloads.md.

**OPN-015** (MAY) Adopting unmanaged client items. P1 **MAY** include "adopt an unmanaged client item" (creating a Download for an item in bonnyread's category without its marker) if it is cheap; otherwise P1 covers the case with manual import from a path, and adoption follows later.
- Question: is adoption needed in P1?
- Phase: P1 or later.
- Source: design/downloads.md §3.5, §6.2 Q9.
- Used by: 05-downloads.md, 14-roadmap.md.

**OPN-016** (MUST) Blocklist entry expiry. Blocklist entries are permanent by default. An entry with reason `no_progress` for a public torrent expires after 30 days.
- Question: should some reasons expire?
- Status: default implemented; users set or clear expiry per entry (`PATCH /api/v1/blocklist/{entryId}`) and per reason (`/api/v1/settings/blocklist-expiry`).
- Phase: P1.
- Source: design/downloads.md §3.4 (Blocklist), §6.2 Q10.
- Used by: 00-overview.md, 04-evaluation.md, 05-downloads.md.

### 3. Evaluation

**OPN-017** (MUST) Library slot vs racing rule on one announce. When a library slot and a racing (autograb) rule both accept the same announce, the library slot grabs and the racing rule skips the announce.
- Question: skip, share one download (cross-seed), or grab twice?
- Phase: later phase (racing mode).
- Source: design/evaluation.md §3.18, §6 Q2.
- Used by: 04-evaluation.md, 14-roadmap.md.

**OPN-018** (MUST) Release enrichment contract. Acquisition's enrichment interface (size, uploader, record label and similar fields fetched through a tracker API or `.torrent` metainfo, and reuse of the fetched `.torrent` at grab time) is fixed by the contract in `03-acquisition.md` and consumed as specified in `04-evaluation.md`.
- Question: what is the agreed enrichment contract?
- Phase: P1 (API enrichment for IRC grows in P2).
- Source: design/evaluation.md §6 Q6; design/acquisition.md §3.4 (`Enricher`).
- Used by: 03-acquisition.md, 04-evaluation.md.

**OPN-019** (MUST) D8 spike attribute-agreement metric. The D8 parser spike reports per-media-kind attribute agreement (source, resolution, modifier, codec, HDR, language) between `rls` and the ported `QualityParser`/`LanguageParser` tests, in addition to structure pass rates. **Closed 2026-12-25:** the measurement and the E1.1 exception register below are the spike result; the default (ported cascades on regexp2, rls not adopted) is unchanged.
- Question: what must the spike measure?
- Status (2026-12-14): open, partial result. On the pinned Arr projection (1,541 of 2,642 inline rows) the regexp2 Arr cascade matched 948 cases, the rls hybrid 542; the hybrid trailed on source, resolution, modifier and group for both kinds, so EVL-017 keeps the documented cascade fallback. The pinned Arr tests carry no codec, HDR or complete revision assertions and the pinned Dictionarry dataset has no custom-format assertions, so those axes stay unmeasured against an upstream reference. Result: `testdata/release-parser/evaluation.md`.
- Status (2026-12-15): CF agreement measured for the runtime cascade only, on the Dictionarry v1 tests (the PCD v2 pin still has none). Through the condition engine, 39 of 45 current CF tests agree. The 6 that do not are listed with reasons: 5 expectations ignore a failing required resolution and 1 is a DVD remux parsed as Bluray. The `dictionarry` lane in `14-roadmap.md` E1.3 has the counts. Nothing was measured for rls.
- Status (2026-12-25): measured on both kinds at the current pins (stock rls `v0.8.1` vs. the runtime `TVFacts`/`MovieFacts`). On every axis with projected Arr assertions the runtime agrees with all of them. Stock rls: Radarr source 156/312, resolution 219/300, modifier 23/74, language 4/11, language_contains 4/139, group 77/181, revision 325/336; Sonarr source 160/352, resolution 231/352, modifier 311/348, language 6/18, language_contains 38/148, group 66/224, revision 348/359. Codec and HDR have no upstream reference by construction: the pinned Sonarr and Radarr parse models have no codec or HDR property. They are measured only on the synthetic corpora (rls and runtime both 32/32 codec and 4/4 HDR for movies, 30/30 and 2/2 for TV). The cascade decision stands. Explicit gaps remain: unprojected Arr rows (Radarr 764 of 1,034 and Sonarr 1,282 of 1,608 inline rows emitted; E1.1 stays open), path and folder entries not scored for rls, the frozen rls projection's ISO table (35 invalid Sonarr language observations), and CF agreement for rls. Result: `testdata/release-parser/attribute-agreement.md`.
- Status (2026-12-25, closed): the exporter now models Sonarr's `XmlCleaner.ReplaceUnicode` input rewrite, `SeriesTitleInfo` property locals (year), unreadable arguments on properties without a corpus axis, and Azerbaijani/Uzbek, which adds 73 Sonarr cases (1,447; 1,355 of 1,608 inline rows); the runtime passes all of them without a parser change (Sonarr floor 1447/1447, Radarr 831/831, attribute agreement re-recorded: rls Sonarr language 6/22, group 67/271, structure 10/699). Every remaining skipped row (253 Sonarr, 270 Radarr) and every unprojected assertion reason is a reviewed exception with its upstream path and line in `testdata/release-parser/arr-exceptions.json`, in 16 row classes with a disposition: out of scope (ISO code lookup, title normalisation, slugs, subtitle file names, parsing service), no corpus axis (scene checks, detection sources, `ParseSeasonTitle`, unaxed properties), spec-excluded (Original, EVL-035), covered elsewhere (wall-clock and random inputs, no-assertion rows) and deferred (regional languages, cleaned-title comparisons, three path shapes). The CI floor tests fail on an unreviewed skip or a stale exception. No exception is a behavioural deviation that needs an upstream bug report. Deferred work that would raise coverage: a regional parse vocabulary (`pt-BR`, `es-419`) in the runtime parsers and language conditions, and a port of Arr's cleaning normaliser. CF agreement stays measured for the runtime only (E1.3); rls, which is not adopted, has none. Evidence: `testdata/release-parser/arr-audit.md` (Reviewed exceptions), `evaluation.md` (E1.1 closure), `sonarr-evaluation.md`.
- Phase: P1 (pre-implementation).
- Source: design/evaluation.md §6 I1, Q8; D8; D20 (attribute authority).
- Used by: 04-evaluation.md, 14-roadmap.md.

### 4. Identity and API

**OPN-020** (MUST NOT) Passkey (WebAuthn) login. v1 **MUST NOT** depend on passkeys; WebAuthn as a login method and second factor comes later.
- Question: passkeys in v1 or later?
- Phase: later.
- Source: design/identity-api-deployment.md §6 open questions.
- Used by: 10-identity-and-access.md, 14-roadmap.md.

**OPN-021** (MUST) **Changed 2026-12-29** by the user (D41). Requester quota default. Request limits are off by default; an administrator can set them for everyone or per user. This replaces the 10 movies and 10 seasons per rolling 7 days that D33 confirmed. Units per kind are the `quota_units` of `02-domain-model.md` DOM-070 (OPN-118).
- Question: default quota values, and unit counting per kind.
- Phase: P1 (movies, TV); P2/P3 kinds later.
- Source: design/identity-api-deployment.md §4.3, §6 open questions.
- Used by: 00-overview.md, 10-identity-and-access.md, 14-roadmap.md.

**OPN-022** (MUST) Mandatory TOTP for Owner/Admin. Users holding the Owner or Admin role must enrol TOTP whenever the server listens on any non-loopback address.
- Question: mandatory TOTP for privileged roles on exposed servers?
- Phase: P1.
- Source: design/identity-api-deployment.md §3.2, §6 open questions.
- Used by: 01-architecture.md, 10-identity-and-access.md.

**OPN-023** (MUST) macOS service mode default. On macOS the desktop installer installs the core as a per-user LaunchAgent by default; a system LaunchDaemon installed by a `.pkg` is offered for "server mode".
- Question: LaunchAgent (no admin, stops at logout) or LaunchDaemon (always on)?
- Phase: P1.
- Source: design/identity-api-deployment.md §3.13, §6 open questions.
- Used by: 01-architecture.md, 13-deployment.md, 14-roadmap.md.
- Status (2026-12-25): implemented in `bonnyread service` (`internal/platform/service`, kardianos/service v1.3.0). macOS defaults to `--scope user`, a LaunchAgent with data in `~/Library/Application Support/bonnyread`. `--scope system` writes a LaunchDaemon running as `_bonnyread` with data in `/Library/Application Support/bonnyread`. The `Service` workflow tests the LaunchAgent lifecycle on macOS, a hardened systemd system unit on Linux and an SCM service under `NT SERVICE\bonnyread` on Windows. Still open: registration through `SMAppService.agent` from the app, the signed and notarised `.pkg`, the desktop installers (Tauri bundler with NSIS hooks, DEP-033; Tauri deb and rpm, DEP-035), the rest of the headless artefacts (goreleaser, `.apk`, tarballs, the Windows zip and the Homebrew formula, DEP-038), start/stop rights for the installing user (DEP-031), and a local endpoint for user services, which the core cannot open without a `bonnyread` group. Since 2026-12-26 the core runs on Windows: SQLite backups publish with `MoveFileEx(MOVEFILE_WRITE_THROUGH)` and flush directory metadata through a writable directory handle (`internal/platform/storage` `Publish`, `SyncDir`), and the named pipe `\\.\pipe\bonnyread` is enabled (`--grant-pairing` takes a user name or SID). Library roots, adoption and placement work on Windows: roots must be the canonical drive-letter or UNC spelling (`filepath.EvalSymlinks` case and long names, no `\\?\` prefix, no junction, mount point or other reparse point in any component, checked by `placement.RealDirectoryPath`); root separation and adoption compare the volume serial and 128-bit file ID (`FILE_ID_INFO`), so case, 8.3 and UNC aliases are detected; opens are handle-relative through `NtCreateFile` with `OBJ_DONT_REPARSE`, so paths beyond `MAX_PATH` work; hardlinks are created between pinned directory handles (`FileLinkInformation`) and fall back to a verified copy across volumes or on SMB; directory metadata is flushed through a reopened writable handle (SMB, which has no directory flush, is accepted); pack change time is `FILE_BASIC_INFO.ChangeTime`. Reflink is implemented on Linux (`FICLONE`) and macOS (`clonefileat`) but not on Windows (ReFS block clone), where placements fall back to a hardlink or a verified copy (IMP-049). The `Windows storage and placement` workflow tests this on NTFS, including junctions, case and short-name spellings, a UNC alias through `\\localhost\C$` and long paths. The `Service` workflow asserts on Windows that the core goes live, answers `bonnyread healthcheck`, writes its pre-migration backup as `NT SERVICE\bonnyread` and serves `GET /api/v1/meta` over the pipe. The Rust client in `desktop/local-pairing` pairs over the pipe (it checks the pipe owner and server process SID, API-095). The Tauri app in `desktop/app` runs the E1.8 first run: it detects, installs and starts the service through `bonnyread service`, pairs over the local endpoint and creates the Owner. The `Desktop pairing and first run` workflow runs that flow headlessly against the real service manager on Linux (systemd), macOS (the LaunchDaemon, because the LaunchAgent has no endpoint) and Windows (SCM). Signing and notarising the app is blocked on developer accounts. The `Packages` workflow builds headless nfpm `.deb` and `.rpm` packages (amd64, arm64) and a headless NSIS installer (amd64), all using `service install`. It is defined to install, upgrade and remove the deb on systemd, install the rpm in a container without systemd, and check only service registration on Windows (docs/packaging.md). The NSIS installer passes `--grant-pairing current-user` (the installing user's SID), and `service install` sets the data directory ACL itself (protected DACL for SYSTEM, Administrators and `NT SERVICE\bonnyread`).

**OPN-024** (MUST NOT) OIDC back-channel logout. v1 **MUST NOT** implement OIDC back-channel logout.
- Question: is back-channel logout needed in v1?
- Phase: later.
- Source: design/identity-api-deployment.md §6 open questions.
- Used by: 10-identity-and-access.md, 14-roadmap.md.

**OPN-025** (MUST) API key default expiry. New API keys expire after one year by default; "never" is allowed for service accounts.
- Question: one year, or no default expiry with a UI warning?
- Phase: P1.
- Source: design/identity-api-deployment.md §3.3, §6 open questions.
- Used by: 00-overview.md, 10-identity-and-access.md.

**OPN-026** (MUST) SSE event replay window. The SSE replay window (for `Last-Event-ID` resumption) is 10 minutes or 50,000 events, whichever retains more (as `12-platform.md` PLT-070 and `11-api-and-clients.md` API-065 specify); a resume outside it gets a "reset" signal and refetches.
- Question: the window size, sized with the event table.
- Phase: P1.
- Source: design/identity-api-deployment.md §3.7, §6 open questions; design/runtime.md §3.6.
- Used by: 11-api-and-clients.md, 12-platform.md, 14-roadmap.md.

**OPN-027** (MUST) OpenAPI server generator choice. The API is spec-first, generated with oapi-codegen (strict server), subject to a 3-endpoint spike (spec-first, validation, SSE documentation, TypeScript client) that runs before committing; Huma and ogen are the fallbacks. **Closed 2026-12-25:** oapi-codegen v2.9.0 strict server is in use; the default is unchanged and Huma and ogen are not needed.
- Question: oapi-codegen, Huma or ogen?
- Status (2026-12-25, closed): the RDM-014 criteria are met by the shipped API rather than a throwaway spike (the earlier 3-handler spike is in `docs/audit/framework-runtime-2026.md`). Spec-first: the one contract `api/openapi/first-live.yaml` (OpenAPI 3.1) generates `internal/api/gen` with oapi-codegen v2.9.0 (`std-http-server`, `strict-server`; `go:generate` pins the version) and runtime v1.10.0; `internal/api` and, for the request operations, `internal/api/requestadapter` (`httpapi.NewWithOperations`) implement its `StrictServerInterface` through `NewStrictHandlerWithOptions`, and the published `api/openapi.yaml` (its bundle) is checked by `scripts/check-api` and oasdiff in CI. Request validation: the strict handlers sit behind kin-openapi `openapi3filter` validation with problem responses (`TestRequestValidation`, `TestTVMonitoringContractValidation`). SSE documentation: the event stream is documented as `text/event-stream` with `Last-Event-ID`, `Cache-Control: no-cache` and `X-Accel-Buffering: no`, and replays from the event store (`TestEventStream`, `TestEventStreamDeliversHealthEvents` resuming from `Last-Event-ID`). TypeScript client: `web/` generates one `schema.d.ts` from the same contract with openapi-typescript 7.13.0 and calls the API through openapi-fetch 0.17.0; `npm run check` fails on drift and the `web-e2e` job drives the browser client against a live server, including the event stream. Not measured here: SSE flushing through a deployment ingress other than the header contract.
- Phase: P1 (pre-implementation).
- Source: design/identity-api-deployment.md §3.6, §6 open questions.
- Used by: 11-api-and-clients.md, 14-roadmap.md.

### 5. Import

**OPN-028** (MUST) Calibre integration role. Calibre is a downstream target only (copy into Calibre after import, or trigger its rescan). bonnyread never delegates file placement to Calibre.
- Question: keep Bookshelf's "Calibre owns placement" roots?
- Phase: P3.
- Source: design/import.md §6.2 Q1.
- Used by: 06-import.md, 14-roadmap.md.

**OPN-029** (SHOULD) Book identification match threshold. The default book match threshold is a distance of 0.30, combined with the per-kind ambiguity margin, validated on the Bookshelf fixtures.
- Question: 0.20 (Readarr), 0.50 (Bookshelf fork), or in between?
- Phase: P3.
- Source: design/import.md §6.1 item 3, §6.2 Q2.
- Used by: 04-evaluation.md, 06-import.md, 14-roadmap.md.

**OPN-030** (MUST) Auto-add unknown artists/authors on scan. Adding unknown artists or authors found during a disk scan (Lidarr's `addNewArtists`) is a per-root-folder option, off by default.
- Question: keep it, and at which default?
- Phase: P2 (music), P3 (books).
- Source: design/import.md §6.2 Q3.
- Used by: 06-import.md.

**OPN-031** (MUST NOT) Audiobookshelf metadata writers. The initial release of each kind **MUST NOT** depend on Audiobookshelf (`metadata.json`/OPF) metadata writers; these come in a later phase.
- Question: are Audiobookshelf writers needed?
- Phase: later.
- Source: design/import.md §3.6, §6.2 Q4.
- Used by: 06-import.md, 14-roadmap.md.

Status of the P1 writers (IMP-074, IMP-075): the Kodi writer (movie and episode `.nfo`, `tvshow.nfo`) and the Plex writer (`.plexmatch`) are implemented for TV and movie, with ids, titles, years and dates only, and are off by default. Their images (`poster`, `fanart`, `folder.jpg`, Plex images) are blocked on the TMDb and TVDB image licence terms. Original titles are not yet stored in the catalog, so none is written; taking over existing metadata is not yet offered.

**OPN-032** (MUST) EPUB metadata tag writing. Rewriting EPUB OPF metadata on import is opt-in (off by default), because it changes the file hash that reader sync (KOReader, Kobo) relies on.
- Question: on or opt-in?
- Phase: P3.
- Source: design/import.md §3.6, §6.2 Q5.
- Used by: 06-import.md.

**OPN-033** (MUST) Missing-file grace period. A MediaFile found missing on scan is marked missing and kept for 7 days before its row is deleted (`file.deleted{reason: missing_from_disk}`); a health alert fires if a whole root is empty or unreachable. **Status:** implemented for movie and TV roots (TV since the TV library parity work: a missing episode file uncovers its episode ItemSlot and never changes monitoring, IMP-080); locally tested on SQLite and PostgreSQL.
- Question: the grace period length.
- Phase: P1.
- Source: design/import.md §3.7, §6.2 Q6.
- Used by: 02-domain-model.md, 06-import.md.

**OPN-034** (MUST) Hash verification of cross-filesystem copies. Hash verification after a cross-filesystem copy is a per-root option, on by default for roots on a network filesystem and off otherwise; size verification always applies.
- Question: default-on for network roots, given the doubled read I/O?
- Phase: P1.
- Source: design/import.md §3.5, §6.2 Q7.
- Used by: 06-import.md.
- Status (2026-12-26): not yet a per-root option. Every placement is verified against the journaled SHA-256: copies hash while they copy, and reflinked or hardlinked stages are re-read before they are published (`internal/domain/importing/placement`). That is stricter than the default and costs the doubled read I/O on every root; `root_folders.verify_hash` exists but is not consulted, and copies stream through the hasher rather than `copy_file_range` (IMP-053).

**OPN-035** (MUST) Episode-title-required import hold. Sonarr's episode-title-required behaviour is kept: a transient `TitleRequired` rejection holds an import while the episode title is "TBA", with the setting Always / BulkSeasonReleases / Never, and a timeout after which the import proceeds. The timeout value is set in `06-import.md`.
- Question: keep it, and with a timeout?
- Phase: P1.
- Source: design/import.md §3.2 (rejection table), §6.2 Q8.
- Used by: 06-import.md.

**OPN-036** (MUST) Library-import rename default. Importing an existing library (unmanaged folders) keeps existing paths by default; renaming to the naming scheme is an explicit option. **Status:** implemented for TV (`POST /api/v1/tv/library-import`, IMP-084 to IMP-086): an unmapped series folder is adopted in place with its TitleSlot path set to the folder, files recorded with `source=library_import` and `transfer=in_place`, and a `disk_import` Intent; renaming stays a separate rename plan. Locally tested on SQLite and PostgreSQL. Proposals read ids from `tvshow.nfo` and `.plexmatch`; embedded tags are not read for TV.
- Question: keep paths or rename?
- Phase: P1.
- Source: design/import.md §4.4, §6.2 Q9.
- Used by: 06-import.md.

**OPN-037** (MUST) Comic file transforms default. Comic transforms (CBR→CBZ, range splitting, ComicInfo.xml) are opt-in, because they force a copy while seeding.
- Question: on by default for new downloads?
- Phase: P3.
- Source: design/import.md §3.6, §6.2 Q10.
- Used by: 06-import.md, 14-roadmap.md.

### 6. Library

**OPN-038** (MUST) Collected editions satisfying singles. A TPB or omnibus satisfying the single issues it collects is a per-title-slot opt-in, off by default (Kapowarr parity).
- Question: should collected editions satisfy the singles?
- Phase: P3.
- Source: design/library.md §4.4, §6.2 Q1.
- Used by: 02-domain-model.md, 04-evaluation.md, 06-import.md, 14-roadmap.md.

**OPN-039** (MUST) Requester availability notification trigger. Requesters are notified when a requested season or series is "complete" (every episode present, aired or not, Seerr parity). Notifying at "caught up" (all aired episodes present) is an option.
- Question: notify at complete, caught up, or both?
- Phase: P1.
- Source: design/library.md §3.8, §6.2 Q2.
- Used by: 02-domain-model.md.

**OPN-040** (MUST) Import-list retraction file deletion. When an item leaves an import list, the `remove_delete_files` retraction action may delete files only for titles whose only intent is that list; titles with any other intent are at most unmonitored.
- Question: keep file deletion (scoped), or cap retraction at unmonitor/remove-keep-files?
- Phase: P1.
- Source: design/library.md §3.7, §6.2 Q3.
- Used by: 02-domain-model.md.
- Status (2026-12-26): retraction implemented (DOM-094) with deletion scoped as stated, but `remove_delete_files` is refused for now: there is no file-deletion path yet, so retraction tops out at `remove_keep_files`, and at `unmonitor` for Titles that downloads still reference.

**OPN-041** (MUST) Import-list manual approval. Import lists support `approval=manual`, under which list entries arrive as pending request intents.
- Question: allow manual approval on lists?
- Phase: P1.
- Source: design/library.md §3.7, §6.2 Q4.
- Used by: 02-domain-model.md.
- Status (2026-12-26): implemented. Lists with `approval=manual` create `pending` intents, approved or declined at `POST /api/v1/import-list-intents/{intentId}/approve|decline` (`import_list:execute`).

**OPN-042** (MUST) Metadata profile filter scope. A metadata profile filters both catalog membership and provider fetches, where the provider supports filtered fetches (relevant to Hardcover and MusicBrainz quotas).
- Question: membership filter only, or also a fetch filter?
- Phase: P2 (music), P3 (books).
- Source: design/library.md §6.2 Q5.
- Used by: 02-domain-model.md, 08-metadata.md, 14-roadmap.md.

**OPN-043** (MUST) Follow "new members" cut-off semantics. A Follow's "new" members are those dated on or after a fixed `from_date`, defaulting to the Follow's creation time, replacing Lidarr's "newer than the newest existing album".
- Question: is the fixed from-date acceptable?
- Phase: P1 (model); P2 (music).
- Source: design/library.md §3.4, §6.2 Q6.
- Used by: 02-domain-model.md.

**OPN-044** (MUST NOT) Alternate TV episode orderings. v1 **MUST NOT** support per-title alternate TVDB orderings (DVD, absolute, alternate); TVDB aired (default) order is the only ordering.
- Question: support alternate orderings in v1?
- Phase: after v1.
- Source: design/library.md §6.1 I5, §6.2 Q7; design/metadata-and-subtitles.md §6.2 Q1.
- Used by: 02-domain-model.md, 08-metadata.md, 14-roadmap.md.

**OPN-045** (MUST) Unknown-title disk auto-add per kind. "Auto-add unknown titles found in a root folder" is available for every media kind, off by default.
- Question: every kind, or music and books only?
- Phase: each kind's phase.
- Source: design/library.md §3.10, §6.2 Q8.
- Used by: 02-domain-model.md, 06-import.md.

**OPN-046** (MUST) Slot inference on a shared root folder. When several slots share one root folder, a scanned file's slot is inferred by profile fit; roots are not required to belong to one slot. An unresolved tie raises `SlotAmbiguous`.
- Question: infer by profile fit, or require one slot per root?
- Phase: P1.
- Source: design/library.md §3.10, §6.2 Q9; design/import.md §6.1 item 2.
- Used by: 02-domain-model.md, 06-import.md.

**OPN-047** (MUST) Specials inclusion scope. `include_specials` is set per title and per request, not globally.
- Question: per title and request, or global (Seerr)?
- Phase: P1.
- Source: design/library.md §6.2 Q10.
- Used by: 02-domain-model.md, 04-evaluation.md.

### 7. Metadata and subtitles

**OPN-048** (MUST NOT) IMDb and Rotten Tomatoes ratings. v1 **MUST NOT** show IMDb or Rotten Tomatoes ratings (no legitimate direct source); IMDb non-commercial datasets as an opt-in download are not in v1.
- Question: drop, or offer IMDb datasets opt-in?
- Phase: P1.
- Source: design/metadata-and-subtitles.md §6.2 Q3.
- Used by: 08-metadata.md.

**OPN-049** (MUST) Subtitle profile granularity. Each item has one subtitle (language) profile, applied to all its slots. A per-slot override may be added later.
- Question: per item, or per slot?
- Phase: P2.
- Source: design/metadata-and-subtitles.md §3.B3, §6.2 Q4.
- Used by: 00-overview.md, 02-domain-model.md, 09-subtitles.md, 14-roadmap.md.

**OPN-050** (MUST) Subtitles on media upgrade. When a media file is replaced by an upgrade, subtitles downloaded for the replaced file are dropped and re-searched; `uploaded` and `manual` subtitles are kept and re-synced to the new file.
- Question: drop and re-search, or keep and re-sync when the release group matches?
- Phase: P2.
- Source: design/metadata-and-subtitles.md §3.B5, §3.B8, §6.2 Q5.
- Used by: 09-subtitles.md, 14-roadmap.md.

**OPN-051** (MUST) Default subtitle sync tool. alass is the default subtitle sync tool; ffsubsync is optional where installed.
- Question: alass or ffsubsync; is a comparison on a sample corpus needed?
- Phase: P2.
- Source: design/metadata-and-subtitles.md §3.B7, §6.2 Q6; open-issues A6.
- Used by: 09-subtitles.md, 14-roadmap.md.

**OPN-052** (MUST) subzero OCR dictionary licence. The subzero OCR-fix dictionaries **MUST NOT** be ported until their provenance and licence are verified; without a compatible licence the OCR-fix mod ships without them.
- Question: what licence do the dictionaries have?
- Phase: P2.
- Source: design/metadata-and-subtitles.md §3.B7, §6.2 Q7.
- Used by: 09-subtitles.md, 14-roadmap.md.

**OPN-053** (MUST) Metadata change-feed spikes. Spikes verify change-feed semantics for TVDB `/updates`, TMDb `/changes` (14-day window), MusicBrainz merged-MBID redirects, ComicVine `date_last_updated` and Hardcover `updated_at`. They are non-blocking: where a feed is missing or unusable, the refresh engine uses age-based refresh policies. **P1 part closed 2026-12-25:** TVDB and TMDb feeds are usable within their documented windows; the default is unchanged. The P2 and P3 feeds stay open.
- Question: which change feeds are usable?
- Status (2026-12-25, P1 part closed): evidence is `docs/verification/p1-metadata-change-feeds.md` (PR #156): official provider documentation plus Go contract tests against loopback servers (`internal/domain/metadata/tvdb` `TestPaginatedChanges`, `TestUpdateCursorBoundaries`, `TestUpdatesDiscardPartialBatch`; `internal/domain/metadata/tmdb` `TestChangesWindowsAndPagination`, `TestChangeCursorBoundaries`, `TestChangesFollowPageLimit`, `TestChangesDiscardPartialBatch`, `TestChangesOverPageLimitRequireFallback`). TVDB v4 `/updates` takes an inclusive Unix-second `since` strictly within 90 days, paged by `links.next`; TMDb `/movie/changes` and `/tv/changes` take UTC date windows up to 14 days and at most 500 pages and carry no per-ID timestamps. Both clients return a complete batch or an error with an empty batch, and `ErrChangeWindow` signals the local window rejection and TMDb page overflow, so the planner falls back to MET-071/MET-072 age-based refresh. Fixture-only: provider behaviour at the exact retention and date edges, time-zone interpretation and cross-page consistency under concurrent updates are unmeasured against the live services, which needs provider accounts (TVDB licensing is E1.10).
- Phase: P1 (TVDB, TMDb); P2/P3 for the others.
- Source: design/metadata-and-subtitles.md §3.A8, §6.2 Q8.
- Used by: 08-metadata.md, 14-roadmap.md.

**OPN-054** (MUST) Hardcover OAuth client registration. The project registers a Hardcover OAuth client (device-authorization grant) and records the implications of Hardcover's clause on commercial use of user-owned data, which is in the legal review scope (D20).
- Question: register a project client; what does the user-data clause imply?
- Phase: P3.
- Source: design/metadata-and-subtitles.md §6.2 Q9; open-issues B12.
- Used by: 08-metadata.md, 14-roadmap.md.

**OPN-055** (MUST) Plug-in ABI payload encoding. Plug-in ABI v1 encodes host↔guest payloads as JSON. A binary encoding (for example CBOR) requires a new ABI version.
- Question: JSON or a binary encoding?
- Phase: P1 (ABI defined); P2 (first plug-ins: subtitle providers).
- Source: design/metadata-and-subtitles.md §3.B10, §6.2 Q10; design/runtime.md §3.12.
- Used by: 09-subtitles.md, 12-platform.md, 14-roadmap.md.

### 8. Profiles

**OPN-056** (MUST) Upstream deletion of an in-use profile. When a linked database's update deletes a profile (or other aggregate) that is in use, the entity is automatically detached into a local copy, the slots keep using it, and the user is notified; the update does not block.
- Question: detach automatically, or block until slots are re-pointed?
- Phase: P1.
- Source: design/profiles.md §3.4.4, §6.2 Q1.
- Used by: 07-profiles.md.

**OPN-057** (MUST) PCD publishing workflow. Publishing a database pushes directly to the configured branch. A "push to a new branch and open a pull request" flow (needing a GitHub/GitLab/Gitea API) is later. **Direct push implemented 2026-12-26:** `POST /api/v1/profile-databases/{id}/publish` queues a `pcd_publish` job (one per database) that pulls first if the head moved, emits one op file, checks it by replay, pushes with the D28 outcome classification (`internal/domain/profiles/pcd/push.go`) and pulls the new commit. `publish-repository` publishes the Local database to an empty repository (PRF-063). Drafts and publishing use OPN-205's (now confirmed) `profile:execute:publish` facet and the first publish and the `writable` setting use `profile:manage`. A failed or unknown publish records a `publish_failed` event and, in the same transaction, the `profile.publish_failed` notification (PRF-109). The PRF-102 health notice naming a custom-format regex that timed out is not implemented; the timeout is counted.
- Question: direct push only, or also a PR flow?
- Phase: P1 (direct push); PR flow later.
- Source: design/profiles.md §3.5.3, §6.2 Q2.
- Used by: 07-profiles.md, 14-roadmap.md.

**OPN-058** (MUST) go-git push from shallow clone. **Closed 2026-12-25 (D28):** the spike (`spike/pcdpush/`) found that go-git v5.19.5 pushes a commit whose parent is the depth-1 shallow tip over HTTPS. The pushed history passes a strict `git fsck`, and this holds for a merge-commit tip and for several commits in one push, so the deepen-on-publish fallback is not needed. A push error does not tell the publisher the outcome. A stale push from a shallow clone is refused before any pack is sent, but go-git reports it as `plumbing.ErrObjectNotFound`, not as non-fast-forward, and a push whose success response is lost errors although the ref moved. After a failed push, the publisher reconciles against the remote tip first: if the tip is the attempted commit, or reaches it, the publish succeeded. PRF-060's restart applies only when the attempted commit is proven absent. A failed tip lookup or any other ambiguous result is unknown and is not replayed. The git CLI stays out of the runtime (`07-profiles.md` PRF-007, PRF-064).
- Question: can go-git push from a shallow clone?
- Phase: P1 (pre-implementation).
- Source: design/profiles.md §3.5, §6.2 Q3.
- Used by: 07-profiles.md, 14-roadmap.md.

**OPN-059** (MUST) Ebook and audiobook score domains. Ebooks and audiobooks are separate score domains, so one book profile set can score the Ebook and Audiobook slots independently; the PCD `readarr` value maps to both.
- Question: one `readarr` domain or two?
- Phase: P3.
- Source: design/profiles.md §3.8.1, §6.2 Q4.
- Used by: 02-domain-model.md, 04-evaluation.md, 07-profiles.md, 14-roadmap.md.

**OPN-060** (MUST) PCD `minimum_version` handling. A database manifest's `profilarr.minimum_version` is informational and is mapped to a PCD compatibility level that bonnyread declares (level 2 initially); a manifest requiring a higher level (Profilarr major 3 or later) is treated like an unsupported schema major.
- Question: map it, or ignore it?
- Phase: P1.
- Source: design/profiles.md §3.7.3, §6.2 Q5.
- Used by: 07-profiles.md.

**OPN-061** (MAY) Profilarr user-ops importer. P1 **MAY** include a one-shot importer of Profilarr user ops (structured `desired_state` JSON) into local patches, if cheap. It is an importer, not a compatibility layer (D7).
- Question: in P1?
- Phase: P1 if cheap; otherwise later.
- Source: design/profiles.md §6.2 Q6.
- Used by: 07-profiles.md, 14-roadmap.md.

**OPN-062** (MUST) Bundled Dictionarry snapshot. Each release bundles a Dictionarry snapshot (MIT, notice kept) so first boot works offline; it is a database of `kind = bundled` that converts in place to the linked `git` database (same ids) on the first successful fetch. Refreshing the snapshot is a release checklist step.
- Question: is the snapshot worth the release chore?
- Phase: P1.
- Source: design/profiles.md §3.5.5, §6.2 Q7.
- Used by: 07-profiles.md, 14-roadmap.md.
- **Decision (2026-12-26, user): network-only for now.** No release ships a bundled snapshot. First boot links Dictionarry over the network and the schedule retries until a fetch succeeds. The snapshot licensing question is item 13 of the RDM-020 legal review. An upstream LICENSE file (with a copyright notice) in Dictionarry-Hub/database would unblock bundling. `scripts/bundle-pcd-snapshot` and the `internal/domain/profiles/pcd/bundled` mechanism stay in the repository, but release builds do not run the script.
- Status (2026-12-26): mechanism implemented, snapshot not shipped. On first boot the `pcd_defaults` job (system schedule `system:pcd.defaults`, at start and daily, off when `BONNYREAD_PROFILE_DEFAULTS=false`) creates the writable Local database (PRF-016) and links Dictionarry-Hub/database `v2`, `auto`, `override`, priority 1 (PRF-014), only when no profile database exists. A build that embeds a snapshot (`internal/domain/profiles/pcd/bundled`, produced by `scripts/bundle-pcd-snapshot`) applies it at once as `kind = bundled` with no network (`pcd.PrepareOffline` replays the bundled schema tag), and the queued link pull converts it in place to `kind = git` keeping entity and profile ids (PRF-015). Without a snapshot the default is linked as `git` and the pull fetches it. The repository commits no snapshot: the Dictionarry database repository has no LICENSE file or copyright notice (only `"license": "MIT"` in `pcd.json`), so there is no MIT notice to keep (docs/audit/findings.md). Shipping a snapshot needs a decision on distribution rights, or an upstream licence file. Evidence: `TestProfileDefaultsSeedBundledThenGit` and `TestProfileDefaultsSeedWithoutSnapshot` (fixture repositories, SQLite), `internal/domain/profiles/pcd/bundled` tests.

**OPN-063** (MUST NOT) Recyclarr configuration translator. P1 **MUST NOT** include a `recyclarr.yml` translator (to trash-pcd plus local patches); it is a later-phase migration aid.
- Question: is a Recyclarr translator in scope?
- Phase: later.
- Source: design/profiles.md §6.2 Q8.
- Used by: 07-profiles.md, 14-roadmap.md.

**OPN-064** (MUST) Condition-level rename journaling. Upstream rename detection journals aggregate names only; a condition renamed inside a custom format is treated as a delete plus an add. Condition-level journaling is later.
- Question: is aggregate-level granularity enough?
- Phase: P1 (aggregate level); later (condition level).
- Source: design/profiles.md §3.3.2, §6.2 Q9.
- Used by: 07-profiles.md, 14-roadmap.md.

### 9. Runtime

**OPN-065** (MUST) Plug-in runtime: Extism vs custom ABI. **Closed 2026-12-17 (D27):** RDM-015 (PR #50, `spike/plugins/`) measured equal performance; the host uses the custom wazero ABI of `12-platform.md` PLT-141, and P1 supports Go guests only.
- Question: Extism or a custom ABI?
- Phase: P1 (pre-implementation).
- Source: design/runtime.md §3.12, §6 open questions 1.
- Used by: 09-subtitles.md, 12-platform.md, 14-roadmap.md.

**OPN-066** (MUST) Plug-in signing trust root. Plug-in packages are signed (minisign/ed25519); the trust root is admin-managed keys only, with an explicit "allow unsigned" toggle that is off by default.
- Question: project key, per-publisher keys, or admin-managed keys only?
- Phase: P1 (host); P2 (first plug-ins).
- Source: design/runtime.md §3.12, §6 open questions 1.
- Used by: 00-overview.md, 12-platform.md.

**OPN-067** (MUST NOT) Declarative entity provisioning. v1 **MUST NOT** include declarative (GitOps-style) provisioning of entities such as indexers, clients and notification targets; settings pinning covers settings only.
- Question: is Grafana-style provisioning needed?
- Phase: later.
- Source: design/runtime.md §3.10, §6 open questions 2.
- Used by: 12-platform.md, 13-deployment.md, 14-roadmap.md.

**OPN-068** (MUST) Cluster log viewer scope. The UI log viewer shows per-job run logs (persisted, cluster-wide) and the serving node's in-memory ring buffer (last 10,000 records at or above the configured level). Logs are not written to the main database.
- Question: is that enough, or should WARN+ go to a bounded DB table?
- Phase: P1.
- Source: design/runtime.md §3.11, §6 open questions 3.
- Used by: 12-platform.md.

**OPN-069** (MUST) Completed job visibility. Completed jobs stay visible in the UI's tasks and queue pages for 7 days, then are pruned; there is no separate summarised job-run history table.
- Question: retention period; separate history table?
- Phase: P1.
- Source: design/runtime.md §3.4, §6 open questions 5.
- Used by: 11-api-and-clients.md, 12-platform.md.

**OPN-070** (MUST) wazero context-close timeout cost. **Closed 2026-12-17 (D27):** `WithCloseOnContextDone` is mandatory, because without it a looping guest stalls the whole process. It costs about 4.6× on loop-heavy guest code per loop iteration, so coarser calls don't help; hot loops become host functions (PLT-139).
- Question: what does per-call timeout enforcement cost?
- Phase: P1 (pre-implementation).
- Source: design/runtime.md §3.12, §6 open questions 6.
- Used by: 12-platform.md, 14-roadmap.md.

**OPN-071** (MUST) Minimum PostgreSQL version and PgBouncer. The minimum PostgreSQL version is 15. PgBouncer is supported in session pooling mode only; transaction pooling is not supported.
- Question: minimum version; is transaction pooling supported at all?
- Phase: P1.
- Source: design/runtime.md §3.3, §6 open questions 7; open-issues A4.
- Used by: 00-overview.md, 01-architecture.md, 13-deployment.md.

**OPN-072** (MUST) SQLite to PostgreSQL `db copy` path. `bonnyread db copy` from SQLite to PostgreSQL is a supported upgrade path, covered by CI tests.
- Question: supported and tested, or best effort?
- Phase: P1.
- Source: design/runtime.md §3.1, §6 open questions 8; D18.
- Used by: 01-architecture.md, 12-platform.md, 13-deployment.md, 14-roadmap.md.

### 10. Items raised while writing the specification

These entries are not Group C items of `open-issues.md`; the spec writers raised them while writing the owning files. They are numbered from OPN-101 in area order; the numbers between the review rules and OPN-101 are left unused. "Source" names the spec requirements where the item was raised, since there is no design-doc question behind them.

#### 10.1 Acquisition

**OPN-101** (MUST) Cardigann regex timeout default. Every regexp2 match in the Cardigann engine runs with a timeout of 100 ms per match; a timeout fails that field extraction, increments `bonnyread_regex_timeouts_total{source="cardigann"}`, and drops a row whose required field timed out.
- Question: is 100 ms per match the right default for definition regexes?
- Phase: P1.
- Source: ACQ-034 (from D1 and design/evaluation.md §3.8).
- Used by: 03-acquisition.md.

**OPN-102** (MUST) Invalid file in a new definition set. A file that fails validation in a newly fetched definition set does not become active; indexers using that id stay on the previously active valid body, and a health warning names the id and the error.
- Question: keep the last valid body per file, or reject the whole set?
- Phase: P1.
- Source: ACQ-048 (derived from design/acquisition.md §3.12).
- Used by: 03-acquisition.md.

**OPN-103** (MUST) Cross-node single-flight mechanism for login and challenge solving. Tracker login is single-flight per indexer and challenge solving single-flight per `(host, egress)` across nodes, with a maximum hold of 60 s, and the holder re-reads shared state after acquiring. The mechanism is the platform's row claim (`12-platform.md` PLT-062): a conditional update of `lock_holder`/`lock_until` on the `IndexerSession` row (ACQ-120) or the `solver_clearance(host, egress_id)` row (ACQ-124, PLT-123). Database advisory locks remain reserved for the migration lock (PLT-008, design/runtime.md §3.5) and leases for long-lived connections. **Status:** the conflict between `03-acquisition.md` and `12-platform.md` is resolved in favour of the row claim (PLT-062 rewritten, 2026-09-28); the default awaits the user's confirmation. The primitive is implemented as `claim.Do` in `internal/platform/claim` and locally tested on SQLite and PostgreSQL 15; solver clearance uses it, and tracker login (ACQ-120) is not built yet.
- Question: confirm the row claim and the `(host, egress)` solver key.
- Phase: P1.
- Source: ACQ-120, ACQ-124, PLT-062 (design/acquisition.md §3.10, §3.15; design/runtime.md §3.5).
- Used by: 03-acquisition.md, 12-platform.md.

**OPN-104** (MUST) Shared payload cache storage. A fetched release payload (for example a `.torrent`) is kept for 5 minutes in a payload cache keyed by `(indexer, release key)` and stored in the database, so that an enrichment fetch followed by a grab, or a grab retried on another node, downloads it once.
- Question: database storage (visible to every node) or a per-node cache; is 5 minutes right?
- Phase: P1.
- Source: ACQ-134 (design/acquisition.md §3.8; design/evaluation.md §4.3).
- Used by: 03-acquisition.md.

**OPN-105** (SHOULD) Racing client-side guards placement. Racing-specific client-side guards (maximum active racing downloads, ignore when slow) are specified with racing mode; whether they belong to acquisition or to `05-downloads.md` is not decided. No default placement is proposed.
- Question: do racing guards live in acquisition or in the download lifecycle?
- Phase: later phase (racing mode, D16).
- Source: ACQ-152 (design/downloads.md §6 Q8).
- Used by: 03-acquisition.md.

**OPN-142** (MUST) **Closed 2026-12-31** by the user (D44), implemented in V13. A Cardigann definition may name one extra HTTPS origin for searches without credentials. The catalogue shows the origin before saving. Login, details and torrent downloads use the configured site. Redirects from the extra origin stay there, and extra-origin requests use the indexer’s proxy with a separate HTTP client that carries no tracker session. The client rejects local IP literals and hostnames and checks DNS answers when it resolves locally. When the proxy resolves the hostname, the client verifies the requested origin and TLS identity, and the proxy controls the resolved address.
- Question: should a definition be allowed to fetch downloads from other hosts, for example hosts listed in its `links`, or any host after a confirmation, and should cookies and the indexer egress apply to them?
- Phase: P1.
- Source: raised while implementing the Cardigann runtime; 03-acquisition.md says nothing on which hosts a definition may reach.
- Used by: 03-acquisition.md.

#### 10.2 Downloads

**OPN-106** (MUST) **Closed 2026-12-29** by the user (D41): the proposed default is adopted. Superseded targets on multi-slot downloads. Supersession is per target: when a new Download takes over a target `(item, slot)` still pending on an older Download in `submitting` or `downloading`, only that target is marked `superseded`; the older Download is abandoned (per OPN-009) only when it has no remaining `pending` targets. Downloads already in `extracting`, `processing` or `importing` are not superseded; the importer's upgrade check decides.
- Status: `TestSupersessionTVKeepsOtherTarget` verifies the per-target outcome and continued work for other targets. `TestSupersessionPackDropsImportingTarget` verifies that an incoming pack can leave an importing target untouched, but cannot replace only part of a running pack. See OPN-009 for retained torrents.
- Question: is per-target supersession, abandoning only when no pending targets remain, the right rule for multi-slot downloads?
- Phase: P1.
- Source: DLD-016 (design/downloads.md §6.2 Q2; D20).
- Used by: 05-downloads.md.

**OPN-107** (MUST) Processing hold failure default. When an external tool marks any held file `failed`, the processing rule's `on_failed` applies, defaulting to `import_blocked(processing_failed)` with a notification and no blocklist entry. A callback for a download not in `processing` returns `409 Conflict` without changing state.
- Question: is "block import and notify, no blocklist" the right default on a processing failure?
- Phase: P1.
- Source: DLD-079 (D20).
- Used by: 05-downloads.md.
- Status (2026-12-27): implemented as the default `on_failed` of `ProcessingRule`, with the 409 on a callback outside `processing` (`internal/app/processing_api.go`); see 05-downloads §11.

**OPN-108** (MUST) Processing hold timeout default. A processing hold times out 6 h after `processing_at`; the default `on_timeout` is `import_blocked(processing_timeout)` with a notification (alternatives: `fail` without blocklist, `import_unprocessed`).
- Question: is 6 h with "block import and notify" the right default?
- Phase: P1.
- Source: DLD-080 (D20).
- Used by: 05-downloads.md.
- Status (2026-12-27): implemented as the `ProcessingRule` defaults (`timeout_seconds` 21600, `on_timeout` import_blocked) with a durable `processing_timeout` job at the deadline; see 05-downloads §11.

**OPN-109** (MUST) Unparseable content reason class. The import rejection `Unparseable` maps to reason class `needs_user` by default; a user may override the class or action of any single code with an `ImportReasonPolicy` row.
- Question: is `needs_user` right for `Unparseable`, or should it be `permanent` or `content_blocked`?
- Phase: P1.
- Source: DLD-084 (design/downloads.md §3.9.2; design/import.md §3.2 stage 6).
- Used by: 05-downloads.md.
- Status (2026-12-27): the proposed default is implemented: `importpipeline.DefaultClass(Unparseable)` is `needs_user`. An `ImportReasonPolicy` row (`import_reason_policies`, `PUT /api/v1/settings/import-reason-policies`) overrides the class or action of a single code.

**OPN-110** (MUST) Blocklist matching scope. A blocklist row matches globally by release identity (info hash for torrents; `(indexer, guid)` for Usenet and DDL; `(title, size)` as fallback), not per Title; the row's recorded scope (container and targets) is for display only.
- Question: global by identity, or scoped to the container or Title the entry was created for?
- Status: implemented as proposed; info hash, `(indexer, key)` and `(title, size)` match globally, targets are recorded for display.
- Phase: P1.
- Source: DLD-090, EVL-058 (design/downloads.md §1.2 I4, §3.4; design/evaluation.md §3.15).
- Used by: 00-overview.md, 04-evaluation.md, 05-downloads.md.

#### 10.3 Evaluation

**OPN-111** (MUST) D8 spike decision criteria. After the D8 parser spike, the implementation is chosen by these criteria in order: (1) it must be able to reach 100% of the structure and attribute corpora, with only upstream-filed expected differences; (2) `rlshybrid` is preferred only if its per-axis attribute agreement is not lower than `cascade`'s on any axis and its combined corpus pass rate is at least equal; (3) otherwise `cascade`. The unused implementation is removed.
- Question: are these the right decision criteria?
- Phase: P1 (pre-implementation).
- Source: EVL-017 (D8.3; D1a; D20).
- Used by: 04-evaluation.md.

**OPN-112** (MUST) Season pack upgrade policy location. The pack upgrade policy (`Any`, `All`, `Threshold n%`) defaults to `All` (Sonarr default) and is a per-kind media setting with a per-TitleSlot override.
- Question: where does the pack policy live (per kind, per profile, per slot), and is `All` the right default?
- Phase: P1.
- Source: EVL-071 (design/evaluation.md §1.6, §3.10, §6 Q5).
- Used by: 04-evaluation.md.

**OPN-113** (MUST) Delay-profile resolution order for slots and tags. The delay in effect for a slot resolves in this order: TitleSlot override → SlotDefinition override → the highest-priority tag-scoped DelayProfile of the profile's database whose tags intersect the title's tags → the quality profile's `delay_profile` → no delay. Autograb rules carry their own delay reference.
- Question: is this order right, in particular tag-scoped profiles ranking above the profile's own delay profile?
- Phase: P1.
- Source: EVL-073, PRF-073 (D20; open-issues B3; design/evaluation.md §3.14, §6 I4).
- Used by: 04-evaluation.md, 07-profiles.md.
- Status: movie and TV share TitleSlot, slot and profile fallback (`TestVideoPolicyFacts`). The tag-scoped match is absent. See PRF-073 for the current resolver.

**OPN-114** (MUST) Coverage gain weighting. The selection objective maximises the number of distinct wanted Items covered first, counting a missing Item and an upgradable Item equally, then compares RankKeys, then release ids.
- Question: should missing Items outweigh upgradable Items in the coverage term?
- Phase: P1.
- Source: EVL-085 (D20; open-issues B7).
- Used by: 04-evaluation.md.

**OPN-115** (MUST) Coverage selection search budget. The optimal selection is computed by exact search with a node budget of 10,000 nodes per component; when it is exhausted, a deterministic greedy fallback is used and counted in `bonnyread_evaluation_selection_fallback_total`.
- Question: is 10,000 nodes the right budget?
- Phase: P1.
- Source: EVL-086 (D20).
- Used by: 04-evaluation.md.

**OPN-116** (MUST) Late target attach to an existing download. A grab of a release whose identity matches a non-terminal Download for the same Title in `submitting`, `downloading` or `extracting` attaches new DownloadTargets to that Download; in any later phase a new grab is created.
- Question: is attaching up to and including `extracting` safe, or should attach stop earlier?
- Phase: P1.
- Source: EVL-091 (D20; ACQ-133).
- Used by: 04-evaluation.md.
- Status (2026-12-27): implemented with this default. Automatic and interactive TV episode grabs (`AttachTVGrab`) and movie grabs (`startGrab`) attach the slot as a pending target of a Download of the same release for the same Title while it is `submitting`, `downloading` or `extracting`; the slot must be free, no submit job is enqueued, and a `target_attached` change and a Grabbed notification are published. Import places a file for the attached target too (EVL-090, `internal/app/import_targets.go`). Code: `internal/platform/store/downloadrow/targets.go`, `internal/platform/store/tv_acquisition.go`, `internal/app/tv_autograb.go`, `internal/app/commands.go`.

**OPN-117** (MUST) Snapshot staleness bound. Each evaluating node compares its snapshot generations with the database at most every 5 s and reloads what is behind, in addition to event-driven updates.
- Question: is 5 s the right bound?
- Phase: P1.
- Source: EVL-102 (A4; D14; design/evaluation.md §3.19).
- Used by: 04-evaluation.md.

#### 10.4 Identity and API

**OPN-118** (MUST) Request quota units per kind. Each user request stores `quota_units` (`02-domain-model.md` DOM-070): TV counts requested seasons (all seasons for a whole-series request), movie counts 1, music counts albums, book counts books, comic counts volumes. Quota usage is the sum of `quota_units` over pending and approved requests in the window (`10-identity-and-access.md` IAM-080, IAM-082); declined and withdrawn requests do not count. **Status:** IAM-080 now defers to DOM-070 (2026-09-28), so the files agree; the default awaits the user's confirmation.
- Question: the unit per kind for music, books and comics; confirm that withdrawn requests do not count.
- Phase: P1 (TV, movie); P2/P3 kinds in their phase.
- Source: DOM-070, IAM-080 (design/identity-api-deployment.md §3.4; O15).
- Used by: 00-overview.md, 02-domain-model.md, 10-identity-and-access.md.

**OPN-119** (MUST) Forward-auth header details. Forward-auth header names are configurable, defaulting to `Remote-User`, `Remote-Groups` (comma-separated), `Remote-Email` and `Remote-Name`. The user header maps to a `forward_auth` identity, or by username when "match by username" is enabled; groups map through the OIDC group rules; JIT provisioning is off by default.
- Question: are these header defaults and the off-by-default JIT provisioning right?
- Phase: P1.
- Source: IAM-047.
- Used by: 10-identity-and-access.md.

**OPN-120** (MUST) **Confirmed 2026-12-27** by the user (D33). Local OS identity binding for pairing. Later local pairing over the local endpoint returns a device credential when the peer OS principal is linked (`local_os`) to a human user whose `allowLocalPairing` setting is on (default on); otherwise the app signs in over loopback HTTP and may then offer to link the OS account. All local pairings are audited.
- Question: is binding an OS account to a user, with local pairing on by default, acceptable?
- Phase: P1.
- Source: API-097.
- Used by: 11-api-and-clients.md.

#### 10.5 Import

**OPN-121** (MUST) Audio tag library binding. Audio probing and tag writing use TagLib; the Go binding is chosen by a spike.
- Question: which TagLib binding (cgo, Wasm or other)?
- Phase: P2.
- Source: IMP-013 (design/import.md §3.2 stage 2; A6).
- Used by: 06-import.md.

**OPN-122** (MUST) Identification ambiguity margins. When the best two candidates resolve to different items within the kind's margin, the result is `Ambiguous` (`AmbiguousMatch`). Margins: a distance difference of at most 0.05 for distance kinds; the same match level for graded matching.
- Question: are these margins right per kind?
- Phase: P1 (TV, movie); later kinds in their phase.
- Source: IMP-026 (design/import.md §3.2 stage 4, §6.1 item 3; D10; A13).
- Used by: 06-import.md.

**OPN-123** (MUST) Naming negative truncation. **Closed 2026-12-14 (D23):** `:-N` is part of the grammar; it keeps the end of the token value and prepends an ellipsis, with the three ellipsis characters counted within N.
- Question: does `:-N` truncate from the start, and is it kept?
- Evidence: Sonarr `a8a82905e7cebad06a8414d84124cd13899abb89`, `TruncatedSeriesTitleFixture` and `TruncatedReleaseGroupFixture` (`src/NzbDrone.Core.Test/OrganizerTests/FileNameBuilderTests/`).
- Phase: P1.
- Source: IMP-061 (design/import.md §3.4 rendering rules).
- Used by: 06-import.md.

**OPN-124** (SHOULD) Slot name naming token. A `{Slot Name}` token is available in the common naming token set, so that slots sharing a root folder can be distinguished in paths.
- Question: add the token to the common set?
- Phase: P1.
- Source: IMP-066 (design/import.md §3.4 token sets; D10; D20).
- Used by: 06-import.md.

**OPN-125** (MUST) Recycle bin retention default. Recycle-bin entries are purged after 7 days by a scheduled job, which emits `recycle.purged` for each purged file.
- Question: is 7 days the right default retention?
- Phase: P1.
- Source: IMP-088 (design/import.md §3.5; design/downloads.md §3.10).
- Used by: 06-import.md.
- Status (2026-12-26): 7 days implemented as the default. `GET`/`PUT /api/v1/recycle-bin` configures a global bin and per-root overrides (path outside every root, the state and download directories; retention 1–3650 days; off by default). `internal/domain/importing/recycle` retires a file under `<bin>/<root id>/<root-relative path>`, with a UTC timestamp suffix on a name collision, by hardlink and unlink on the root's filesystem or a size-checked copy otherwise, and can restore it; each retirement is a `recycle_entries` row. The daily `import.recycle_bin` housekeeper purges due entries and publishes `recycle.purged{rootId, path, contentKey}` on the `library` topic (IMP-087, IMP-088). Since 2026-12-27 movie and TV episode upgrades retire the replaced files (06-import.md IMP-044 implementation note): the Record transaction plans each file's bin path and `recycle_entries` row, and the `retire_clean` job moves it there after Record (`recycle.Plan`, `recycle.MoveTo`).

#### 10.6 Library

**OPN-126** (MUST) Merge fold collision rule. When a merge fold collides on a unique key, the older row survives, its `ItemSlot.monitored` is `true` if either row was monitored, and its coverage is recomputed from the moved FileLinks.
- Question: is "older row survives, union of monitoring" the right reconciliation of design/library.md §3.6 and design/metadata-and-subtitles.md §A6?
- Phase: P1.
- Source: DOM-037.
- Used by: 02-domain-model.md, 08-metadata.md.
- Status: the default is implemented for movie and TV folds (`TestMovieIdentityFoldAndRelink`, `TestTVIdentityFold`). A TV fold waits for every unresolved mapping; an administrator confirms each proposed replacement pair that needs confirmation.

**OPN-127** (MUST) Default slot definitions on first boot. First boot creates one default slot per media kind: `tv/HD`, `movie/HD`, `music/Lossless`, `book/Ebook`, `comic/Digital`.
- Question: are these the right default slots and names?
- Phase: P1 (TV, movie); other kinds in their phase.
- Source: DOM-039 (D4; design/library.md §4 examples).
- Used by: 02-domain-model.md.

**OPN-128** (MUST) Hand-monitored specials without `include_specials`. A special monitored by hand on a title with `include_specials=false` is grabbable by RSS and interactive search, but does not appear in `missing` and is not backlog-searched.
- Question: should hand-monitored specials also be backlog-searched?
- Phase: P1.
- Source: DOM-054 (design/library.md §4.1, reconciled with O2).
- Used by: 02-domain-model.md.
- Status (2026-12-26): implemented in the derived queries (`internal/domain/library/wanted`): a season-0 episode counts in `missing` and availability only when `Title.include_specials` is set (DOM-053), so a hand-monitored special elsewhere is neither listed by `GET /api/v1/wanted/missing` nor a backlog candidate. Tests: `internal/domain/library/wanted` on SQLite and PostgreSQL.

**OPN-129** (MUST) Auto-unmonitor on delete default. The setting `library.unmonitor_on_delete` defaults to off; when on, deleting the last covering file of an ItemSlot unmonitors it, except for deletion reasons `upgrade`, `manual_override` and `missing_from_disk`.
- Question: off by default?
- Phase: P1.
- Source: DOM-085 (O8).
- Used by: 02-domain-model.md.
- Status: the default is off. The recycle-bin API exposes the setting and the web app has no control for it (`TestDeliberateFileDeletion`).

**OPN-130** (MUST) Movie availability delay scope. The movie availability delay is a global library setting `library.movie_availability_delay_days`, default 0.
- Question: global setting, or per movie/profile as in Radarr?
- Phase: P1.
- Source: DOM-089 (O3; Radarr `Movie.cs`).
- Used by: 02-domain-model.md.
- Status: the global setting and zero default are implemented. `TestMovieAvailabilityHTTP` covers the settings and per-slot override, and `TestMovieAvailabilityGatesAutomaticSearchAndRSS` covers the effective delay.

#### 10.7 Metadata

**OPN-131** (MUST) TMDb TV fallback episode-order mapping layer. If the TVDB free/OSS tier is refused, TV falls back to TMDb as structure authority with an episode-order mapping layer producing TVDB-equivalent season, episode and absolute numbering (from TMDb episode groups, `external_ids.tvdb_id` and XEM's TVDB origin). The layer's design is not yet specified.
- Question: how is the mapping layer designed, and is it needed (TVDB application outcome)?
- Status (2026-12-26, closed as not needed): the project owner submitted the TVDB application and received a TVDB key on 2026-12-21 (`docs/decisions.md` D20, "TVDB application (2026-12-21)"). TVDB stays the TV structure authority, so the fallback mapping layer is not built. MET-017 still keeps the structure authority a single binding. Project keys ship in official builds from CI secrets (D32, 2026-12-27).
- Phase: P1 (contingency).
- Source: MET-018 (D20; open-issues B9; verification/metadata-services.md F2).
- Used by: 08-metadata.md.

**OPN-132** (MUST) TMDb purge scope for titles and dates. A TMDb data purge keeps the fields the library needs to operate (titles, original title, year, release dates) as well as ids.
- Question: do titles and dates count as purgeable TMDb data?
- Phase: P1.
- Source: MET-067 (D20; design/metadata-and-subtitles.md §6.1 item 3).
- Used by: 08-metadata.md.

#### 10.8 Profiles

**OPN-133** (MUST) Extension schema repository, naming and licence. The bonnyread extension schema is a PCD-style, semver-tagged schema repository, applied after the upstream schema as a second `pcd.json` dependency, strictly additive, with `bx_` table prefixes. Its repository location, name and licence are not yet chosen.
- **Closed 2026-12-26 (user decision):** the repository is `gpdl49/bonnyread-pcd`, under the MIT licence. It stays private until the user approves publishing it.
- Question: where does the repository live, what is it called, and under which licence?
- Phase: P1.
- Source: PRF-067 (D20; design/profiles.md §6.1 issue 1).
- Used by: 07-profiles.md.

**OPN-134** (MUST) Portable references in publishable autograb rules. In a publishable autograb rule, the download-client/action binding and external-exec or webhook conditions are local-only fields (local-layer patches, never emitted); indexer scoping uses indexer tags or indexer definition ids, not local numeric ids.
- Question: are tags and definition ids enough for portable indexer scoping?
- Phase: later phase (racing mode); schema in P1.
- Source: PRF-070 (D20; design/evaluation.md §3.18).
- Used by: 07-profiles.md.

#### 10.9 Runtime and deployment

**OPN-135** (MUST) **Superseded 2026-12-29** by the user (D41): P1 is configured by environment variables only, so there is no configuration file. The earlier default follows. Bootstrap config file format and location. The bootstrap configuration file is TOML at `<DATA_DIR>/config.toml`, unless `--config` names another path. It ranks below flags and `BONNYREAD_<KEY>` environment variables and above built-in defaults.
- Question: TOML, and at that location?
- Phase: P1.
- Source: PLT-014, DEP-061 (open-issues A8; D20; design/runtime.md §3.10).
- Used by: 12-platform.md, 13-deployment.md.

**OPN-136** (MUST) Notification template language. **Closed 2026-12-16 (D26):** templates are logic-less Mustache, with a default template per event type and per-target overrides (`12-platform.md` PLT-154). Email (SMTP) is the first templated destination after webhooks (PLT-155); webhook and script payloads stay the canonical envelope.
- Question: which template language do default and override templates use?
- Phase: P1.
- Source: PLT-078 (design/runtime.md §3.7; I8).
- Used by: 12-platform.md.

**OPN-137** (MUST) Unauthenticated metrics listener. There is no unauthenticated metrics endpoint: the admin listener is off by default, and `/metrics` and `/metrics/cluster` require a credential with `metrics:read` (probes stay unauthenticated).
- Question: should an unauthenticated metrics option exist (for example on a private admin listener)?
- Phase: P1.
- Source: DEP-011 (design/identity-api-deployment.md O10).
- Used by: 12-platform.md, 13-deployment.md.
- Status (2026-12-26): the admin listener is implemented as specified (`BONNYREAD_ADMIN_ADDR`, off by default; the Helm chart sets `:9979`). `/metrics` and `/metrics/cluster` go through the API authoriser with `metrics:read`, probes are unauthenticated, and `/debug/pprof` exists only with `BONNYREAD_PPROF=true` behind `system:manage` (`cmd/bonnyread/deploy.go`, `httpapi.RequirePermission`). The chart's post-install hook registers a Metrics scraper key with `bonnyread admin create-service-account --preset metrics --key-file`. No unauthenticated option was added.

**OPN-138** (MUST) Probe endpoint paths. Health probes are `/livez` (process responsive) and `/readyz` (database reachable, schema compatible, LISTEN subscribed, not draining), unauthenticated, served on both the main and admin listeners.
- Question: are these paths and semantics right?
- Phase: P1.
- Source: DEP-012.
- Used by: 01-architecture.md, 11-api-and-clients.md, 12-platform.md, 13-deployment.md.

**OPN-139** (MUST) Numbering used in TV file names. Season, episode and absolute tokens render the canonical numbers in `EpisodeInfo` (TVDB default order, or the mapping layer's numbers in the RDM-023 fallback). XEM scene numbers and `use_scene_numbering` affect parsing and search only. A scene-numbered release is renamed to its TVDB numbers. v1 has no scene-numbering tokens and no per-scheme numbering option.
- Question: should users be able to name files with scene numbering, which some anime and renumbered-series users want?
- Positions: (a) canonical numbers only (proposed; Sonarr's behaviour, keeps names stable when XEM maps change); (b) a per-scheme `numbering: canonical | scene` option; (c) extra `{Scene Season}`, `{Scene Episode}` and `{Scene Absolute}` tokens, falling back to the canonical numbers where there is no mapping. Options (b) and (c) need rename plans whenever an XEM map changes and have no Sonarr golden tests.
- Phase: P1.
- Source: IMP-096; MET-019, MET-023; Sonarr `Organizer/FileNameBuilder.cs` at `a8a82905e7cebad06a8414d84124cd13899abb89`.
- Used by: 02-domain-model.md, 06-import.md, 08-metadata.md.

**OPN-140** (MUST) TV season and specials folders. A TV scheme has a `SubFolder.Season` template (default `Season {season}`) and a separate `SubFolder.Specials` template (default `Specials`), used for season 0. The TitleSlot setting `season_folder` (default true) turns both off, so that episode files go directly into the series folder.
- Question: do specials get their own folder template, and where does the season-folder on/off switch live?
- Positions: (a) separate specials template and a per-TitleSlot switch (proposed; Sonarr's `SpecialsFolderFormat` and `Series.SeasonFolder`, scoped per slot like the rest of TitleSlot); (b) one `SubFolder` template rendered with season 0 (`Season 00`), which drops a template but cannot hold the separate specials format of presets imported from Sonarr; (c) the switch as an empty sub-folder template in a per-TitleSlot scheme override, which needs no new TitleSlot field but needs a separate scheme for each flat-layout title.
- Phase: P1.
- Source: IMP-064, IMP-099; DOM-043; design/import.md I14.
- Used by: 02-domain-model.md, 06-import.md.

**OPN-141** (MUST) Source of the local air date. `EpisodeInfo.air_date` stores the structure authority's local first-air date unchanged (TVDB `EpisodeBaseRecord.aired`; TMDb `air_date` in the fallback). It is the date used for `{Air Date}`, the daily parse index and daily search. `Item.release_at` remains the UTC instant used for availability and scheduling (`08-metadata.md` MET-014 defines how TVDB `aired` and `airsTime` combine).
- Question: is a separate stored local date right, or should the local date be derived?
- Positions: (a) store the published local date (proposed; Sonarr keeps `AirDate` and `AirDateUtc` apart, and the stored date matches what scene releases of daily shows carry); (b) store a series time zone (`SeriesInfo.air_time_zone`) and derive the local date from `release_at` (rejected for v1; MET-014 derives `release_at` from the published local date using TVDB's documented zone rule, and can be off by one around DST); (c) render the UTC date of `release_at`, which gives the wrong date for late-evening broadcasts west of UTC (rejected).
- Phase: P1.
- Source: IMP-098; DOM-014; MET-014; TVDB v4 OpenAPI `docs/swagger.yml` at `ebb7cad70824a6702e2f322b0b2d7e7491ea6108`; Sonarr `Tv/Episode.cs`, `MetadataSource/SkyHook/SkyHookProxy.cs` at `a8a82905e7cebad06a8414d84124cd13899abb89`.
- Used by: 02-domain-model.md, 03-acquisition.md, 04-evaluation.md, 06-import.md, 08-metadata.md.

### 11. Review and closure

**OPN-073** (MUST) Every requirement elsewhere in the specification that depends on an unconfirmed choice **MUST** carry an `[OPN-NNN]` tag naming an entry in this file.

**OPN-074** (MUST) A new open item **MUST** take the next unused number of its block (OPN-001–072 are the closed set of Group C items; OPN-101–199 are items raised while writing a spec file, grouped by area in §10; OPN-201–299 are cross-file review findings needing a decision, in the section "Review findings needing a decision"), **MUST** be added to the index, and **MUST NOT** reuse or renumber an existing ID. Numbers left unused between blocks stay unused.

**OPN-075** (MUST) When an item is closed, its entry and index row **MUST** record the outcome and date; if the default changed, every file in its "Used by" list **MUST** be updated in the same change, and `docs/decisions.md` or `docs/design/open-issues.md` gains a record of the decision.

**OPN-076** (SHOULD) Items decided by a spike (OPN-019, OPN-027, OPN-053, OPN-058, OPN-065, OPN-070, OPN-121) **SHOULD** be closed with the spike's measured result attached, before the dependent implementation work in `14-roadmap.md` starts.

## Flows

**Closing an open item**
1. The user reviews an entry and confirms or changes the default.
2. The entry and its index row are updated with the outcome (OPN-075).
3. If the default changed, each "Used by" file is updated and its `[OPN-NNN]` tag is kept as traceability.
4. If a spike result contradicts the default, the entry is reopened with the measured result and a new proposed default; it is not closed silently.

## Non-goals

- This file does not hold Group A resolutions or Group B decisions from `open-issues.md`; those are accepted or decided and are specified directly in the owning files.
- It does not restate the requirements that use each default; see the "Used by" files.

## Traceability

| Source | Entries |
|---|---|
| open-issues.md §C Acquisition | OPN-001–008 |
| open-issues.md §C Downloads | OPN-009–016 |
| open-issues.md §C Evaluation | OPN-017–019 |
| open-issues.md §C Identity and API | OPN-020–027 |
| open-issues.md §C Import | OPN-028–037 |
| open-issues.md §C Library | OPN-038–047 |
| open-issues.md §C Metadata and subtitles | OPN-048–055 |
| open-issues.md §C Profiles | OPN-056–064 |
| open-issues.md §C Runtime | OPN-065–072 (the first runtime bullet is split into OPN-065 and OPN-066) |
| Raised while writing the specification (no design-doc question) | OPN-101–142 |
| Cross-file consistency review, needing a decision | OPN-201–209 |
| Transport decisions, closed | OPN-210, OPN-211 |
| Download client identity, closed | OPN-212 |
| Implementation gaps, decided 2026-12-29 | OPN-213, OPN-215–217, OPN-219, OPN-220 |
| NZBFast integration questions, closed | OPN-218 |
| Preset application, closed | OPN-214 |

## Review findings needing a decision

**OPN-212** (MUST) **Closed 2026-12-26** by the user: option (a), accept the gap for P1. Deluge daemon identity behind the Web UI. Bonnyread reaches Deluge only through a Deluge 2 Web UI, which forwards every call to whichever daemon it is connected to at that moment. Stock Deluge 2.1.1 exposes no daemon identity bound to the Web session or checked as a condition of an add or resume (`internal/domain/downloads/deluge/daemon-identity.md`). A Deluge target is therefore identified by its URL and mode, as for qBittorrent and Transmission, and a daemon swapped behind the same Web UI is not detected as a different client. Each torrent is still checked: an add is refused if the daemon already has the hash (never adopted), the paused add is confirmed by hash, save path and state before it is resumed, and observations match by hash and save path (DLD-034). After a swap, a submitted download therefore shows as `marker_absent` or a failed resume; it is never matched to someone else's torrent. Options:
- **(a) Accept the gap for P1 (proposed default).** Keep the current URL-and-mode identity and per-torrent checks, document the limit, and add no deployment contract.
- **(b) Dedicated deployment contract.** Bonnyread issues an operator-managed target UUID bound to one daemon state directory and one dedicated Web UI, and suspends mutations whenever continuity is lost (the proposal in `daemon-identity.md`). This needs deployment controls outside the stock Web JSON-RPC, and documentation and support for them.
- **(c) Gate Deluge.** Hide or refuse Deluge for managed dispatch until (b) exists.
- Phase: P1.
- Source: DLD-027, DLD-034; `internal/domain/downloads/deluge/daemon-identity.md`.
- Used by: 05-downloads.md.

**OPN-213** (MUST) **Closed 2026-12-29** by the user (D41): renames are queued and applied automatically when renaming is on. Rename plans triggered by metadata changes. IMP-068's second sentence is not implemented. Its first sentence is: `GET /api/v1/naming/rename-plan` renders every movie and TV file in scope, diffs the result against the current paths, and `POST /api/v1/naming/rename-plan/apply` renames only the changed entries (IMP-073 extras move with their file). The second sentence is not: a metadata change that alters a rendered name (an episode title replacing "TBA", or an upstream renumbering under IMP-096) does not yet trigger a rename plan. The user sees the change only after reopening or refreshing the plan, and applies it by hand. Apply runs synchronously in the request under the library root lock, not as a `lib:title` job (IMP-093).
- Question: when metadata refresh changes a rendered name and rename is on, should Bonnyread apply the rename automatically, or only raise the plan for the user to apply?
- Proposed default: queue a per-title rename plan after metadata refresh and apply it automatically when rename is on, matching Sonarr.
- Phase: P1.
- Source: IMP-068, IMP-096; `internal/app/naming_rename_plan.go`, `internal/app/naming_rename_apply.go`.
- Used by: 06-import.md.

**OPN-214** (SHOULD) **Closed 2026-12-27** by the user. A linked database's naming, media-settings and quality-size presets are decoded, materialised as `NamingPreset`, `MediaSettingsPreset` and `QualitySizePreset`, listed (`GET /api/v1/naming-presets`, `/media-settings-presets`, `/quality-size-presets`) and published, but they never drive Bonnyread's settings on their own. Each kind gets a one-time apply action (`profile:manage`, audited with the source database, preset and commit). It copies the preset's values into Bonnyread's own settings once: the naming schemes (IMP-064), the per-kind media settings that evaluation reads, and the quality sizes (EVL-063). There is no live link, so a later pull never changes those settings. See PRF-110.
- Phase: P1.
- Source: PRF-078, PRF-110.
- Used by: 07-profiles.md.

**OPN-215** (MUST) **Closed 2026-12-29** by the user (D38): P1 uses TVDB numbering only; TheXEM follows after P1. TheXEM wiring and scene-mapping source for P1. D33 decides against a separate scene-mapping repository for P1 because TheXEM and the runtime-fetched datasets cover it. The TheXEM client (`internal/domain/metadata/xem`) and `ApplyXEMMappings` (`internal/domain/metadata/repo/tv_scene.go`) are tested, but no job or handler calls them, and the scene-mapping dataset has no default repository. A default install therefore parses and searches with TVDB numbering only.
- Question: wire TheXEM before P1 exits, or accept TVDB numbering only for P1?
- Proposed default: wire it, as RDM-005 and MET-022–024 require.
- Phase: P1.
- Source: D33; MET-022–024; RDM-005.
- Used by: 08-metadata.md, 14-roadmap.md.

**OPN-216** (MUST) **Closed 2026-12-29** by the user (D38): all limits close in P1 except IRC, anime and scene-numbered series, which follow after P1. TV acquisition sources. RSS polling and IRC announces are evaluated against monitored movies only. Automatic TV grabs accept candidates from Newznab indexers only (`tvIndexers` in `internal/app/tv_autograb.go`); episode search queries the other drivers, but their results are rejected as `IndexerUnavailable`. Every TV search spends the reserved `interactive` budget class (`searchKind` in `internal/app/backlog_scheduler.go`). Daily, anime and scene-numbered series are never grabbed automatically.
- Question: which of these limits may remain at the P1 exit?
- Proposed default: none; ACQ-003, ACQ-066, ACQ-096 and EVL-103 already require them.
- Phase: P1.
- Source: ACQ-003, ACQ-066, ACQ-096; EVL-103; status notes in `03-acquisition.md` and `04-evaluation.md`.
- Used by: 03-acquisition.md, 04-evaluation.md, 14-roadmap.md.

**OPN-217** (MUST) **Closed 2026-12-29** by the user (D38). Single-episode TV upgrades and parity between supported season packs and singles are P1 work. D45 includes torrent season packs. V14 uses one torrent for all gain targets and the existing pack import journal.
- Status: Usenet season packs support gain-only upgrades and automatic redownload for still-wanted episodes. Non-full ranges must improve every covered episode. `TestTVPackKeepsNonGainFiles`, `TestTVPackFailureQueuesOnlyWantedGains` and `TestTVAutomationE111` cover upgrade, recovery and the end-to-end path. Torrent season packs are P1 work (D45).
- Question: must all of these close before the P1 exit?
- Proposed default: yes.
- Phase: P1.
- Source: IMP-032, IMP-031, IMP-078, IMP-095; EVL-063, EVL-071; DLD-051–063, DLD-088, DLD-089, DLD-122; status notes in `05-downloads.md` and `06-import.md`.
- Used by: 04-evaluation.md, 05-downloads.md, 06-import.md, 14-roadmap.md.

**OPN-218** (MUST) **Closed 2026-12-29** by the user (D39): the chart, version range and locked downloads change; the rest is confirmed as built. NZBFast integration questions Q1–Q13. `design/nzbfast-integration.md` §16 asks 13 questions that no decision record confirms, although the client has shipped. Its last column records the implemented behaviour. The implementation differs from the recommendation on Q5 (one instance only), Q6 (exactly v1.11.0 then; a qualified range since #389), Q10 (constant priority), Q11 (attach within one Title only), Q7 and Q12 (not built); it follows Q2, Q3, Q4, Q8 and Q9 in part, and Q1 fully. Q13 (filing upstream requests) cannot be determined from the repository.
- Question: confirm the shipped behaviour for P1, or require the recommendation, per question.
- Proposed default: confirm the shipped behaviour for P1 and schedule the differences separately.
- Phase: P1.
- Source: D21; design/nzbfast-integration.md §16.
- Used by: 05-downloads.md, 13-deployment.md.

**OPN-219** (MUST) **Closed 2026-12-29** by the user (D37): restructure now; the default below was rejected. Package structure. ARC-021, ARC-022, ARC-024–026 and ARC-028 specify `platform/`, `domain/` and `kinds/` packages, a module Registrar and a dependency test. The code has one level of packages under `internal/`, and `internal/app` holds the job workers and most TV and movie workflow code. RDM-003 (kinds as modules a build can exclude) depends on the specified structure.
- Question: restructure before P1 exits, or amend ARC-021–028 and RDM-003?
- Proposed default: amend the specification to the flat layout for P1, and settle the module boundary before the first P2 kind starts.
- Phase: P1.
- Source: ARC-021–028; RDM-003; `01-architecture.md` §4 status note.
- Used by: 01-architecture.md, 14-roadmap.md.

**OPN-220** (MUST) **Closed 2026-12-29** by the user (D35): bundle it, when package work resumes after P1. `ffprobe` for package installs. D31 makes imports wait when no live node has `ffprobe`, on the premise that images and desktop installers bundle it. Only the container image does; the `.deb`, `.rpm` and Windows packages do not, and there are no desktop installers yet.
- Question: bundle `ffprobe` in the packages, declare it as a package dependency, or leave it to the user?
- Proposed default: bundle it, as the image does.
- Phase: P1.
- Source: D31; IMP-015; ARC-055; `docs/packaging.md`.
- Used by: 06-import.md, 13-deployment.md.

These entries were found by the cross-file consistency review of 2026-09-28. Each records a gap or conflict that the review could not resolve mechanically without a product decision. Each gives both positions and a proposed default; the specification currently cites the entry where the gap shows. Mechanical fixes made by the same review are not listed here.

**OPN-201** (MUST) Owner of the credential store for external services. Credentials for external services (metadata-source keys and tokens such as the TVDB bearer token and Hardcover refresh token, subtitle-provider credentials, and similar) are held in one platform-owned `service_credential` table (`12-platform.md`): kind, owning area and subject, write-only secret fields (D16), `Test()` result and last validation time. `08-metadata.md` `MetadataSourceState.credential_id` and `09-subtitles.md` `SubtitleProvider` reference it.
- Positions: (a) one shared table, which MET-084 (limits per credential), MET-091 (per-credential `Test()` and periodic validation) and `MetadataSourceState.credential_id` already assume; (b) secret fields on each owning entity or settings namespace (`12-platform.md` PLT-018, PLT-022), with no separate table. `08-metadata.md` named `02-domain-model.md` as owner and `09-subtitles.md` named a `Credential` table of `02-domain-model.md`, but neither exists; `10-identity-and-access.md`'s `Credential` table holds user sessions and keys only.
- Proposed default: (a), owned by `12-platform.md`.
- Phase: P1.
- Source: MET-016, MET-084, MET-090, MET-091; SUB-062; `08-metadata.md` and `09-subtitles.md` data models.
- Used by: 08-metadata.md, 09-subtitles.md, 12-platform.md.

**OPN-202** (MUST) Plug-in archive helper limits and captcha solver configuration. The host's archive extraction for plug-ins (`archive_list`/`archive_read`, and the host-side extraction of SUB-038) is limited by admin settings `plugins.archive_max_bytes` (default 50 MiB uncompressed per archive) and `plugins.archive_max_entries` (default 1,000). `captcha_solve` uses a captcha-solving service configured as a platform entity like `solver` (kind, URL, write-only key, optional egress).
- Positions: fixed platform defaults with admin settings (proposed) versus limits requested per manifest within a platform ceiling (as memory is, PLT-149). For captcha: a platform entity (proposed) versus plug-in-local settings, which would put a third-party key inside each plug-in's configuration.
- Proposed default: as stated; the numbers are to be validated against Bazarr's provider archives.
- Phase: P2.
- Source: PLT-147; SUB-038, SUB-061; design/metadata-and-subtitles.md §B7, §B10 (limits named but not sized).
- Used by: 09-subtitles.md, 12-platform.md.

**OPN-203** (MUST) Owner and schema of the shared item history. Several files write or read a "history" that no file defines: `05-downloads.md` DLD-109 compacts `DownloadEvent` rows into it, `09-subtitles.md` SUB-007 records subtitle events in it, `06-import.md` IMP-044 writes it in the Record step, `02-domain-model.md` DOM-036 moves it on merges, `04-evaluation.md` EVL-059 says downloads write it, and `10-identity-and-access.md` IAM-062 scopes "item history". Proposed default: one `History` table owned by `02-domain-model.md`: `{item?, slot_definition?, title?, event_type, download_id?, media_file_id?, actor, data JSON, at}`, written in the same transaction as the event it records, retained for 365 days by default.
- Positions: (a) one shared table owned by `02-domain-model.md` (proposed; matches the Arr "history" view per item and slot); (b) no shared table: each area keeps its own records (`DownloadEvent`, `ImportRun`, subtitle events, `ReleaseDecision`) and the UI composes the item history from them.
- Phase: P1.
- Source: DLD-109; SUB-007; IMP-044; DOM-036; EVL-059; IAM-062.
- Used by: 02-domain-model.md, 05-downloads.md, 06-import.md, 09-subtitles.md.

**OPN-204** (MUST) "Why not grabbed" API shape. `04-evaluation.md` EVL-100 requires the Item page to answer "why not grabbed" from `ReleaseDecision` and `PendingGrab` and says API shapes are owned by `11-api-and-clients.md`, which defined none. Proposed default: `GET /api/v1/items/{id}/slots/{slotId}/decisions` (cursor-paged `ReleaseDecision` rows with findings and rank keys) and `GET /api/v1/items/{id}/slots/{slotId}/holds` (`PendingGrab` rows), permission `library:read`.
- Positions: per-ItemSlot sub-resources (proposed) versus a global `GET /api/v1/decisions?itemId=&slotId=` list.
- Phase: P1.
- Source: EVL-097–EVL-100; API-106.
- Used by: 04-evaluation.md, 11-api-and-clients.md.

**OPN-205** (MUST) Profile permission names vs the IAM vocabulary. `07-profiles.md` PRF-108 names `profiles:read`, `profiles:write`, `profiles:author` and `profiles:admin`, and PRF-036/PRF-068 use them; `10-identity-and-access.md` IAM-061/IAM-062 fixes the resource `profile` and the actions `read|create|update|delete|execute|approve|manage`, and forbids other files to add actions. Proposed default: `profiles:read` → `profile:read`; `profiles:write` → `profile:update` (local layer, conflict resolution); `profiles:author` → `profile:execute:publish` (a new facet for drafts and publishing); `profiles:admin` → `profile:manage` (link, unlink, credentials, strategy, policy, priority, extension dependency). IAM-071's `profile:*` row for Manager then grants database administration too, which should be confirmed.
- **Closed 2026-12-26 (user decision):** confirmed as proposed, including the Manager's database administration through IAM-071's `profile:*`.
- Positions: map onto IAM's actions with one new facet (proposed) versus adding `author`/`admin` actions to IAM-061 (contradicts its closed action list).
- Phase: P1.
- Source: PRF-036, PRF-068, PRF-107, PRF-108; IAM-061, IAM-062, IAM-071.
- Used by: 07-profiles.md, 10-identity-and-access.md, 11-api-and-clients.md.

**OPN-206** (MUST) API id format vs int64 table keys. `11-api-and-clients.md` API-010 said API ids are UUIDv7 strings; `02-domain-model.md` DOM-001 gives every domain table an int64 auto-increment id, while `05-downloads.md` (`Download.id`) and `10-identity-and-access.md` (`User`, `AuditEvent`) use UUIDs. Proposed default: API ids are opaque strings; tables keep their key types; int64 keys are exposed as decimal strings (so clients never rely on the format).
- Positions: (a) opaque strings over mixed key types (proposed; no schema change); (b) UUIDv7 keys for every table exposed by the API (changes DOM-001 and every edge); (c) a separate public UUID column on int64 tables.
- Phase: P1.
- Source: API-010; DOM-001; DLD-001 (Download UUID); `10-identity-and-access.md` data model.
- Used by: 02-domain-model.md, 11-api-and-clients.md.

**OPN-207** (MUST) `grabbable` predicate. `02-domain-model.md` DOM-088 assigns `grabbable(i,s)` (early grabs such as TV RSS for unaired monitored episodes) to `04-evaluation.md`, and EVL-057 referred back to `02-domain-model.md`; neither defined it. Proposed default: `grabbable(i,s) := monitored(i,s)` (ItemSlot and TitleSlot monitored), independent of `released`, of `include_specials` (DOM-054) and of `search_hold`, which suppresses only automatic searches (DOM-083); interactive search ignores monitoring (DOM-086).
- Positions: whether `search_hold` also blocks RSS and IRC grabs (proposed: no), and whether an unreleased movie is grabbable before its minimum availability (proposed: no; EVL-076 defers it, which already applies).
- Phase: P1.
- Source: DOM-054, DOM-083, DOM-088; EVL-057, EVL-076.
- Used by: 02-domain-model.md, 04-evaluation.md.

**OPN-208** (SHOULD) Event naming: Go type names vs notifiable ids. `02-domain-model.md`, `04-evaluation.md` and `08-metadata.md` name events in CamelCase (`ItemSlotMonitoringChanged`, `AvailabilityChanged`, `EntityMerged`, `TitleAdded`, `LateMembersAppeared`, `ItemRenumbered`, `GrabStarted`), while `05-downloads.md`, `06-import.md` and `12-platform.md` use dotted lowercase ids (`download.grabbed`, `file.imported`) that form the webhook contract (PLT-074, PLT-075). Proposed default: CamelCase names are the Go event types; every event that is notifiable or exposed to webhooks gets a dotted lowercase id `<area>.<event>`, listed by its owning file (for example `AvailabilityChanged` → `request.available` for the requester notification of DOM-091).
- Positions: two naming layers with an explicit mapping (proposed) versus renaming every domain event to the dotted form.
- Phase: P1.
- Source: DOM-081, DOM-083, DOM-091; EVL-093; MET-058; PLT-074.
- Used by: 02-domain-model.md, 04-evaluation.md, 08-metadata.md, 12-platform.md.

**OPN-209** (MUST) Signal that reports a search's grabs. `05-downloads.md` DLD-118 needs the downloads grabbed for a dispatched `search_id` to set the SearchIntent's outcome; `03-acquisition.md` ACQ-090 emits `SearchCompleted{search_id}` when the queries finish, before evaluation commits any grab. Proposed default: evaluation emits `SearchEvaluated{search_id, grabbed []DownloadID}` after the grab transactions of that search's batch (`04-evaluation.md` §5.1), and the backlog scheduler sets the outcome from it; `SearchCompleted` is kept for the budget and lane bookkeeping.
- Positions: a second signal from evaluation (proposed) versus acquisition waiting for evaluation before emitting `SearchCompleted`, which couples the two areas.
- Phase: P1.
- Source: ACQ-090; DLD-118; EVL-103.
- Status (2026-12-27, partial): the backlog scheduler sets a dispatched SearchIntent's outcome in the search's own completion transaction (`searchCompleted` in `internal/app/backlog_scheduler.go`). A movie search reports at most one Download. A queue-dispatched TV episode search reports every Download it grabbed or joined, including a season pack. Failed searches report `failed`; user-started searches report no grabs, and season searches are not queue intents. Grabs made later by hold-resolution jobs are not added to the outcome. A separate `SearchEvaluated` signal is not implemented.
- Used by: 03-acquisition.md, 04-evaluation.md, 05-downloads.md.

## Closed transport decision

**OPN-210** (MUST) **Closed 2026-12-22**, confirmed 2026-12-29 by D40's evaluation. Keep the native Transmission transport in `internal/domain/downloads/transmission` for Transmission 4.0.x (RPC v17) only. It uses the shared outbound HTTP policy, keeps daemon text out of errors and does not retry a write whose outcome is unknown. The real-daemon qualification and synthetic restart test are described in the [README](../../README.md#transmission-qualification).
- Phase: P1.
- Source: DLD-027.
- Used by: 05-downloads.md.

**OPN-211** (MUST) **Closed 2026-12-26** by the user (D29), confirmed 2026-12-29 by D40's evaluation. Keep the native Deluge and rTorrent transports: `internal/domain/downloads/deluge` speaks the Deluge 2 Web UI JSON-RPC and `internal/domain/downloads/rtorrent` speaks rTorrent 0.9.8 HTTP XML-RPC, both through the shared outbound HTTP policy, without daemon text in errors and without replaying a write whose outcome is unknown. DLD-027 names them. They are qualified against fixture daemons only (`TestTorrentClient*` in `internal/app`); no real-daemon qualification has run. The managed-daemon identity gap in `internal/domain/downloads/deluge/daemon-identity.md` stays open separately.
- Phase: P1.
- Source: DLD-027.
- Used by: 05-downloads.md.
