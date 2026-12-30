# 14. Roadmap

This file specifies how bonnyread is delivered: the deliverables and exit criteria of each phase, the spikes that must run before the work that depends on them, the gates that must pass before the first public release, and the items explicitly deferred beyond the phases. It does not restate area behaviour; each deliverable points to the file that specifies it. Applies to P1, P2 and P3, and to later work.

## Concepts

- **Phase.** A delivery stage with a fixed media-kind and feature scope (D2): **P1**, **P2**, **P3**. "Later" means after P3 or unscheduled.
- **Deliverable.** A feature set, specified elsewhere, that a phase ships.
- **Groundwork.** Schema and pipeline work shipped in an earlier phase so a later phase needs no schema rewrite or rescan (D2; open-issues A17).
- **Exit criterion.** A verifiable condition that must hold before a phase is declared complete.
- **Spike.** A time-boxed experiment that decides an open item. Its result is attached to the open item in `15-open-items.md` (OPN-076).
- **Release gate.** A condition that must hold before the first public release, independent of phase.
- **Deferred item.** A feature explicitly out of P1–P3 scope, recorded so that interfaces stay ready for it.

## Requirements

### 1. General

**RDM-001** (MUST) Phases **MUST** be delivered in order P1, P2, P3. A phase's deliverables **MUST NOT** require a schema rewrite of data created by an earlier phase; additive, expand/contract migrations are allowed. _Source: D2; open-issues A7._

**RDM-002** (MUST) The data model for every media kind (Title, Item, SlotDefinition, per-kind quality axes, FileLink M:N) **MUST** exist from the first P1 release, even where the kind's behaviour ships later. _Source: D2; 00-overview.md OVR-002._

**RDM-003** (MUST) Media kinds of later phases **MUST** be implemented as modules that a build can exclude, and an excluded or not-yet-released kind **MUST NOT** appear in the UI, API listings or permissions defaults. _Source: design/runtime.md §3.1._

**RDM-004** (MUST) Work that depends on a spike (§5) **MUST NOT** be committed to until the spike's open item is closed or its documented fallback is chosen. _Source: D8; open-issues §C._

### First live milestone

The [project plan](../project-plan.md) and [implementation handoff](../implementation-handoff.md) define the approved movie workflow on Centerpoint. The complete P1 deliverables and exit criteria follow.

### 2. Phase 1: TV, movies, indexers, profiles, download handling, requests

_Amended 2026-12-29 (D34–D42)._ The [delivery plan](../delivery-plan.md) splits the remaining work into tasks.

**RDM-005** (MUST) P1 **MUST** deliver the following.

| Area | Deliverable | Spec |
|---|---|---|
| Parser | Ported Sonarr and Radarr golden corpora (first task of P1, before parser implementation); the parser chosen by the D8 spike; regexp2 with timeouts and `\p{IsBlock}` normalisation; Lidarr, Bookshelf and Kapowarr fixtures ported as data (run in their phases) | 04 |
| Library | Catalog, Title/Item/Edition, SlotDefinition/TitleSlot/ItemSlot, Follow, Intent, Exclusion, MediaFile/FileLink with root-relative paths; TV and movie kinds; wanted and availability queries; import lists | 02 |
| Metadata | TVDB v4 (project key, optional user PIN) as canonical TV source, or the TMDb TV fallback per RDM-027; TMDb for movies, images, ratings and cross-ids, with change-driven refresh and release dates for movies; runtime-fetched scene-mapping and anime-id datasets (never embedded, MET-028); TMDb 180-day rule enforcement; attribution | 08 |
| Acquisition | One Indexer with facets; fresh Go Cardigann engine with a purpose-built template interpreter; Prowlarr v11 definitions fetched by commit and stored in the DB [OPN-001], with a searchable public tracker catalogue; Newznab/Torznab/RSS; RSS loop for movies and TV; IRC ingest with an embedded autobrr baseline [OPN-002]; P1 native indexers (BTN, PTP, HDBits, BeyondHD, AnimeBytes, FileList, the Avistaz family, IPT/TorrentDay where YAML is inadequate); budgets and the DB-backed rate limiter; FlareSolverr-compatible solvers and proxies | 03 |
| Evaluation | Canonical quality model (per-kind axes); custom formats; per-slot profiles and scoring; upgrade, proper/repack and delay rules; coverage-aware selection; one download feeding several slots; explainable findings | 04 |
| Downloads | qBittorrent, Transmission, Deluge, rTorrent, NZBFast and torrent blackhole adapters (aria2 and Flood after P1, DLD-028); phase/retention state machine; duration-based policies; extraction with staging root; seeding manager; blocklist; backlog scheduler; DDL-ready interfaces (link groups, resolve step) without DDL | 05 |
| Import | Identification, decisions, transfer (rename, reflink, hardlink, copy), naming engine, extras, library scan and watch, external processing hold state, missing-file handling, TV and movie kinds | 06 |
| Profiles | PCD engine: link, pull, pin, materialise, local/draft patches, override/align/ask conflicts (user value in effect under `ask`), authoring and direct-push publishing [OPN-057]; Dictionarry as default; bundled snapshot [OPN-062]; extension schema for announce conditions, autograb rules and slot/tag-scoped delay | 07 |
| Requests | Request Intents with approval, per-slot requestability and auto-approval, quotas [OPN-021], issues, TMDb discovery with TMDb→TVDB resolution | 02, 08, 10 |
| Identity | Built-in auth (argon2id, TOTP), OIDC, Plex/Jellyfin/Emby login, sessions, device credentials, API keys, RBAC default roles, scopes, audit log, forward-auth opt-in (off) | 10 |
| API and clients | `/api/v1` OpenAPI (generator chosen by spike [OPN-027]), SSE with replay [OPN-026], static SvelteKit web UI built with Vite 8 and Rolldown, generated TypeScript client | 11 |
| Platform | River durable job queue, Bonnyread schedules, leases for IRC and file watcher, events with outbox, notifications/webhooks/scripts/alert sinks, health checks (including filesystem co-location), `/metrics` and `/metrics/cluster`, WASM plug-in host [OPN-065], backup/restore with optional encryption and sanitised export, capability-routed jobs | 12 |
| Deployment | Container image (`CGO_ENABLED=0`, bundled ffprobe and fpcalc), Helm chart with PostgreSQL and an optional bundled NZBFast (D35, D39) | 13 |

_Status (2026-12-27):_ P1 deliverables known to be missing or partial include TV acquisition from RSS and from non-Newznab indexers, TV upgrades and season pack parity (D38), and movie metadata refresh (`08-metadata.md` MET-070 status). The status notes in each owning file have the detail.

_Source: D2; D4; D20; design/acquisition.md §3.13; open-issues A1–A20._

**RDM-006** (MUST) P1 **MUST** ship the groundwork for P2 and P3:
1. subtitle sidecar files indexed into the shared subtitle table with language, HI and forced flags;
2. subtitle stream dispositions recorded by the shared probe;
3. TMDb discovery and TMDb→TVDB id resolution for requests;
4. per-kind quality axes (Video, Audio, Text, Archive) and M:N file↔item links in the schema;
5. the plug-in ABI and host (subtitle providers are its first P2 users);
6. DDL-ready release and download interfaces (release as link groups, grab-time resolve).

_Source: open-issues A17; design/metadata-and-subtitles.md §6.1 item 7; D11; D15._

**RDM-007** (MUST) P1 exit criteria:

| # | Criterion |
|---|---|
| E1.1 | Every case of the ported Sonarr and Radarr parser corpora passes, or is listed as a reviewed exception with the upstream bug reference (D20 attribute authority) |
| E1.2 | The Cardigann golden suite renders every template in every active **public** v11 definition against recorded fixtures without error, or the catalogue shows the definition as unsupported (D38); failures are listed per definition (open-issues A19) |
| E1.3 | Every Dictionarry v2 custom-format pattern compiles after normalisation, and custom-format results on v2's sample releases match Profilarr v2 or have a verified explanation |
| E1.4 | _Exit claim moved to P2 (D36); the tests stay in CI._ Platform conformance tests (job claim, dedupe, leases, schedules, rate limiter) pass on SQLite and on PostgreSQL 15 with at least two nodes |
| E1.5 | _Moved to P2 (D36)._ A rolling upgrade across one schema migration runs with N-1 compatibility; oasdiff reports no breaking API change against the previous stable release, starting with the first one (D42) |
| E1.6 | _Not required for P1 (D35)._ `db copy` from a populated SQLite install to PostgreSQL passes its CI test |
| E1.7 | Security invariants have tests: no unauthenticated mode, query-string credentials rejected, first Owner created only through the bootstrap paths (local-endpoint pairing, setup URL, bootstrap owner; IAM-002), one authoriser for every entry point |
| E1.8 | _Not required for P1 (D35)._ The desktop first run (install service, pair over local socket, create Owner) works on Windows, macOS and Linux |
| E1.9 | Every P1-scoped spike (RDM-018) is closed in `15-open-items.md` |
| E1.10 | The TVDB licensing outcome is known and, if refused, the fallback of RDM-027 is shipped |
| E1.11 | TV automation: a standard and a daily series are monitored, grabbed automatically, imported and upgraded, from Usenet and from a public torrent tracker (D38) |
| E1.12 | The Helm chart installs and upgrades with the bundled NZBFast and PostgreSQL (D35, D39) |
| E1.13 | The supervised live trial of D42 passes |

_Status (2026-12-25), E1.1:_ every discovered row of the pinned Sonarr and Radarr `ParserTests` is projected or a reviewed exception. The runtime passes all 1,447 Sonarr and 831 Radarr cases; the 253 and 270 skipped rows and every unprojected assertion are listed with upstream path and line in `testdata/release-parser/arr-exceptions.json`, which the `parser-floor` CI job checks against each pinned export. None is a behavioural deviation, so none carries an upstream bug reference. _E1.2 (partly met, 2026-12-26):_ the `cardigann-golden` CI job fetches the pinned Prowlarr `definitions/v11` (DefaultPin `223d3b1`, tree `5bf55e6`) at test time and runs `v11inventory -suite`. The suite checks each definition's YAML load, v11 schema and filter regexes, template compilation and synthetic rendering, the runtime parser, request building for keyword, RSS, TV and movie queries on the site's own host (OPN-142), static extraction blockers, and recorded fixtures where they exist. It compares the per-definition failures with `internal/domain/acquisition/cardigann/testdata/prowlarr/expected-failures.json`, so a new failure fails CI and a fixed one must be removed from the list. Verified locally at the pin: all 557 definitions load, validate, compile, render, parse and build requests, and 497 have no failure in any stage. Sixty were listed: 53 had extraction blockers (45 templated selectors) and 7 send searches to another host, which the runtime refuses. _Update (2026-12-29):_ templated selectors are supported ([#392](https://github.com/gpdl49/bonnyread/pull/392)), so 542 definitions have no failure and 15 are listed. `1337x` passes with a synthetic page. Of the 81 public definitions, 79 pass; `thepiratebay` and `yts` search through another host. Recorded response fixtures, made with `cmd/cardigannrecord` from public searches without accounts, cover 4 definitions (`internetarchive`, `linuxtracker`, `thepiratebay`, `nyaasi`), and all 4 pass. Two engine gaps found while recording, ISO dates with a trailing zone and one bad HTML row failing a whole response, were fixed to match Prowlarr (`cmd/v11inventory/README.md`, Recording fixtures). Still open: recorded coverage of the other 553 definitions. 476 definitions are not `type: public` and need private-tracker accounts to record. The remaining public ones need more recording; some sites block automated clients. _E1.9:_ the P1 spikes of RDM-018 are closed in `15-open-items.md`: OPN-019, OPN-027, OPN-053 (TVDB, TMDb part), OPN-058, OPN-065 and OPN-070. _E1.4 (2026-12-27):_ besides the two-pool conformance tests on both engines (`internal/platform/store/CONFORMANCE.md`, E1.4 coordination checks), `TestPostgresMultiProcessCluster` runs two worker nodes as separate OS processes on one PostgreSQL schema and checks node registration, LISTEN readiness, ephemeral NOTIFY delivery, exactly-once schedule dispatch, single-holder leases with fencing-token handover, and the shared rate key's quota, spacing and cooldown across the processes. CI runs it on PostgreSQL 15. _E1.10 (met 2026-12-26):_ the TVDB outcome is known. The project owner received a TVDB key on 2026-12-21 (`docs/decisions.md` D20, "TVDB application"), so P1 ships TVDB as the canonical TV source (RDM-027) and the TMDb TV fallback (RDM-023, OPN-131) is not needed. D32 (2026-12-27) decides that official builds inject the project keys from CI secrets. The Dockerfile and `scripts/build-ldflags` accept them, but `image.yaml` and `packages.yaml` do not pass them yet, so current builds carry no project key.

_Status (2026-12-27), E1.5 (partly met):_ `TestPostgresRollingUpgradeKeepsPopulatedTVSubtitleRequestRows` keeps a store on the current build working while an expand migration is applied. No release tag exists, so no real N-1 binary has been tested and `scripts/check-api-compatibility` compares with `origin/main` instead of a previous P1 release. D32's first pre-release tag is meant to supply both, but `scripts/p1-release-tag` matches stable tags only, so the API check would not pick up a tag such as `v0.1.0-alpha.1` without a change. _E1.6:_ `bonnyread db copy` exists (`cmd/bonnyread/db_copy.go`) with populated-copy tests in `cmd/bonnyread/db_copy_test.go`. _E1.8:_ the `Desktop pairing and first run` workflow passed its first-run and local-pairing jobs on Ubuntu, macOS and Windows at `e934f5f6`; the run as a whole is marked failed because its macOS Tauri shell build job was cancelled.

### 3. Phase 2: subtitles, music and high availability

**RDM-008** (MUST) P2 **MUST** deliver:

| Area | Deliverable | Spec |
|---|---|---|
| Subtitles | Subtitle profiles [OPN-049], wanted computation, embedded-track detection, search orchestration, matching and scoring, post-processing, sync (alass default [OPN-051]), upgrade handling [OPN-050] | 09 |
| Subtitle providers | Wave 1 at launch: opensubtitlescom, subdl, subsource, gestdown, jimaku, animetosho, napiprojekt; wave 1b JSON regional providers after launch; all as signed WASM plug-ins | 09, 12 |
| Music | Music kind: artist/album/release/track model, Lossless/Lossy slots, metadata profiles [OPN-042], follows | 02 |
| Music metadata | MusicBrainz (+ Cover Art Archive, AcoustID) direct with rate-limited queues, incremental refresh and optional user-run mirror | 08 |
| Music import | Distance-based identification ported with Lidarr fixtures, fingerprinting as escalation only, audio tag writing | 06 |
| Music evaluation | Audio quality axes and music CF conditions via the PCD extension schema or upstream schema changes; project starter database for music | 04, 07 |
| High availability | Several replicas, configurable worker pools, rolling upgrades, failover tests, node-safe IRC grabs and several NZBFast instances (D36) | 05, 12, 13 |
| Clients | Live updates for Requesters (D41) | 10, 11 |
| Clients | Requesters set up their own notifications (D41) | 10, 12 |
| Indexers | Redacted, Orpheus and the Gazelle family as natives, with API enrichment for IRC | 03 |

_Source: D2; design/metadata-and-subtitles.md §3.B11; design/acquisition.md §3.13; D20._

**RDM-009** (MUST) The PCD schema route for non-video kinds (upstream proposal to `Dictionarry-Hub/schema`, or the extension-schema fallback) **MUST** be settled before music evaluation work starts. _Source: D20; design/profiles.md §6.1 item 1._

**RDM-010** (MUST) P2 exit criteria:

| # | Criterion |
|---|---|
| E2.1 | Ported Lidarr identification fixtures pass, or are listed as reviewed exceptions (including cases changed by ambiguity rejection, D10) |
| E2.2 | A first import of a 5,000-album library completes within MusicBrainz limits without exceeding the shared rate limiter's budget |
| E2.3 | Wave-1 subtitle providers pass their recorded fixtures; subtitle matching uses the main release parser (D1c) |
| E2.4 | The subzero OCR dictionary licence is resolved before the OCR-fix mod ships [OPN-052] |
| E2.5 | Music starter database is published and linkable |
| E2.6 | E1.4 and E1.5 hold with several replicas, and the failover tests pass (D36) |

### 4. Phase 3: books and comics

**RDM-011** (MUST) P3 **MUST** deliver:

| Area | Deliverable | Spec |
|---|---|---|
| Books | Book kind with Ebook and Audiobook slots, per-slot preferred edition, separate score domains [OPN-059]; Hardcover (OAuth device flow) primary, OpenLibrary fallback, Audnexus/AudiobookDB; book identification [OPN-029]; Calibre downstream only [OPN-028] | 02, 06, 07, 08 |
| Comics | Comic kind; ComicVine (per-user key) with Metron optional; Usenet and torrent through the indexer layer; collected editions [OPN-038]; comic transforms [OPN-037] | 02, 06, 08 |
| DDL | Optional, isolated DDL module: declarative site definitions [OPN-007], host resolvers (core streams bytes), per-host quota via budgets | 03, 05 |
| Indexers | MyAnonamouse native | 03 |
| Profiles | Starter databases for books and comics | 07 |

_Source: D2; D3d; D10; D11; design/acquisition.md §3.13; open-issues A11._

**RDM-012** (MUST) P3 exit criteria:

| # | Criterion |
|---|---|
| E3.1 | Ported Bookshelf and Kapowarr fixtures pass, or are listed as reviewed exceptions |
| E3.2 | An ebook and an audiobook of the same book import into their two slots with different editions |
| E3.3 | _Withdrawn (D34)._ |
| E3.4 | DDL site and host definitions pass fixture tests; the DDL module can be disabled without affecting other protocols |
| E3.5 | Hardcover OAuth client is registered and its user-data clause is covered by the legal review [OPN-054] |

_Status (2026-12-15), E1.3:_ the `dictionarry` CI lane (`scripts/fetch-dictionarry`, `TestDictionarry`) fetches Dictionarry at pinned commits and verifies a hash manifest. Measured locally: all 659 v2 and 487 v1 patterns compile after normalisation, and every v2 custom format compiles for movies and TV. The v2 pin has no CF tests. Of the v1 tests, 366 of 400 pattern tests and 39 of 45 current CF tests pass, and the remaining 40 are listed in `scripts/dictionarry-pending.json`. Another 241 v1 CF tests are stale upstream: they were recorded against conditions the format no longer has, so the lane excludes them. _Update (2026-12-29):_ 39 remain, each with a verified cause in Dictionarry's v1 fixtures or patterns ([report](../verification/dictionarry-disagreements.md), [#398](https://github.com/gpdl49/bonnyread/pull/398)). They have not been reported upstream, so E1.3 stays open.

_Status (2026-12-29), E1.3:_ the pinned Dictionarry v2 comparison locally compiles all 667 patterns and compares 443,904 pairs on 1,734 movie and series releases. Both engines match 9,364 pairs. The 363 remaining differences have [verified causes](../verification/dictionarry-disagreements.md) checked by `TestDictionarry`.

_Status (2026-12-25), E1.7:_ all three first-Owner paths exist: local-endpoint pairing (API-096), the headless setup URL (API-100: single-use bootstrap secret printed with `BONNYREAD_SETUP_URL_LOG`, `POST /api/v1/setup/claim` and `/complete`, `bonnyread setup-url` over the local endpoint on Unix) and `BOOTSTRAP_OWNER_*` (API-101, username and password file). Remote device pairing (API-099) is implemented. Tests: `TestFirstLiveAuthenticationContract` pins the API-006 public operation list; `internal/api/security_invariants_test.go` checks query-credential rejection, the same-origin check, forged forward-auth headers and session-only pairing at each new entry point; `internal/app/auth_bootstrap_test.go` and `auth_pairing_test.go` cover the flows on SQLite and PostgreSQL. OIDC sign-in (IAM-030–IAM-037, F2) is implemented in `internal/domain/identity/oidc` and `internal/app/auth_oidc.go`: PKCE S256 with state and nonce in a 10-minute signed cookie, JWKS refresh on an unknown `kid` at most once a minute, discovery backoff capped at 15 minutes with an `oidc.provider_unavailable` health issue, dotted claim paths, group sync with the default role and `no_role`, JIT on or off, `BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP` (API-101) and `BONNYREAD_OIDC_SEED` (DEP-064). `TestOIDCSignInGroupSync` (SQLite and PostgreSQL) and `TestOIDCBootstrapOwner` run against the fixture provider in `internal/domain/identity/oidc/oidctest`; the invariant tests cover the two public OIDC redirects. Not yet implemented: link by verified e-mail (IAM-012; users have no e-mail column). RP-initiated logout (IAM-038) is implemented (2026-12-27; see `10-identity-and-access.md`). Native sign-in (API-102) is implemented for OIDC and passwords (`internal/app/auth_native.go`): the exchange code is the session token and the S256 challenge sealed with AES-GCM under a key derived from the OIDC state key, and the exchange converts the session into a device credential in one transaction, which makes the code single-use. A native password sign-in that would need TOTP enrolment is refused with `totp_enrolment_required`, because enrolment needs a web session. `internal/app/auth_native_test.go` covers both paths end to end against the fixture provider. Native media-server sign-in follows the media-server sign-in work. Forward-auth (IAM-045–IAM-049) is implemented in `internal/api/forward_auth.go` and `internal/app/auth_forward.go`: off by default and Owner-only (`GET`/`PUT /api/v1/auth/forward-auth`), refused while `BONNYREAD_TRUSTED_PROXIES` is empty, headers honoured only from peers inside `BONNYREAD_TRUSTED_PROXIES`, `forward_auth_group` rules that cannot assign Owner or Admin, no Owner sign-in, `ambiguous_credentials`, and one audited `auth.login` per user per day; `X-Forwarded-For` sets the audited client IP only behind a trusted proxy. `TestForwardAuth` (SQLite and PostgreSQL) and `internal/api/forward_auth_test.go` cover it. Forward-auth principals are not asked to enrol TOTP (the proxy is the authenticator) and cannot use session-only operations. Media-server sign-in (IAM-040–IAM-043, F3) is implemented in `internal/domain/identity/mediaserver` and `internal/app/auth_media_server.go` on a minimal `MediaServer` sign-in row (to be merged into the DOM-111 connection when it lands): the plex.tv PIN flow in the browser with owner, home and shared access checked by machine identifier, Jellyfin and Emby `AuthenticateByName`, the three policies, one `media_server_default` assignment per new user, tokens discarded, and lost access disabling the identity and revoking the sessions it issued. `TestMediaServerSignInPlex` and `TestMediaServerSignInJellyfinEmby` (SQLite and PostgreSQL) run against the fixtures in `internal/domain/identity/mediaserver/mediaservertest`, and the invariant tests cover `POST /api/v1/auth/media-server/{serverId}` and its session-only link endpoint; Jellyfin Quick Connect is not implemented. With forward-auth and media-server sign-in, every sign-in entry point is covered by the invariant tests, which closes E1.7.

### 5. Spikes

**RDM-013** (MUST) The D8 parser spike **MUST** run after the Sonarr and Radarr corpora are ported and before parser implementation. It measures `rls` (autobrr fork) as tokeniser and attribute layer against the corpora and reports: structure pass rate per corpus; per-kind attribute agreement (source, resolution, modifier, codec, HDR, language) with the ported `QualityParser`/`LanguageParser` tests [OPN-019]; and latency. The result chooses between ported cascades on regexp2 and the hybrid (rls for tokens and attributes, cascades for numbering). _Source: D8; D20; design/evaluation.md §6 Q8._

_Status (2026-12-14):_ a measured partial run on the pinned corpora keeps ported cascades on regexp2; 24 of the 40 representative cascade patterns compile under RE2 unchanged and 16 need lookaround. Coverage gaps and the per-axis results are in `testdata/release-parser/evaluation.md` and OPN-019.

_Status (2026-12-25):_ done. OPN-019 is closed with per-kind attribute agreement on both kinds and every unprojected Arr row recorded as a reviewed exception (`testdata/release-parser/attribute-agreement.md`, `arr-exceptions.json`).

**RDM-014** (MUST) The API generator spike **MUST** implement three endpoints spec-first with oapi-codegen strict server, covering request validation, SSE documentation and a generated TypeScript client, before API work is committed; Huma and ogen are the fallbacks [OPN-027]. _Source: design/identity-api-deployment.md §6._

_Status (2026-12-25):_ done. OPN-027 is closed: the shipped API uses oapi-codegen v2.9.0 strict server with kin-openapi request validation, a documented and tested SSE stream, and an openapi-typescript client checked in CI.

**RDM-015** (MUST) The plug-in spike **MUST** compare the Extism Go SDK with a custom wazero ABI on per-call timeouts, memory caps and instance pooling [OPN-065], and measure the cost of `WithCloseOnContextDone` on a hot path such as subtitle scoring [OPN-070]. It runs before the plug-in host is built in P1. _Source: design/runtime.md §6 open questions 1, 6._

**RDM-016** (SHOULD) Metadata change-feed spikes **SHOULD** verify TVDB `/updates` and TMDb `/changes` (14-day window) in P1, MusicBrainz merged-MBID redirects in P2, and ComicVine `date_last_updated` and Hardcover `updated_at` in P3. They are non-blocking: the refresh engine falls back to age-based policies [OPN-053]. _Source: design/metadata-and-subtitles.md §6.2 Q8._

_Status (2026-12-25):_ P1 part done. TVDB `/updates` and TMDb `/changes` are verified against provider documentation and fixture contract tests (`docs/verification/p1-metadata-change-feeds.md`); live-edge behaviour is unmeasured. The P2 and P3 feeds remain open under OPN-053.

**RDM-017** (MUST) The go-git spike **MUST** verify pushing from a depth-1 clone before publishing is built; the fallback is deepening the fetch on publish only; the git CLI never becomes a runtime requirement (`07-profiles.md` PRF-064) [OPN-058]. _Source: design/profiles.md §6.2 Q3._

**RDM-018** (MUST) Spike schedule:

| Spike | Open item | Must close before | Phase |
|---|---|---|---|
| D8 parser / rls, incl. attribute agreement | OPN-019 | Parser implementation | P1 (start) |
| oapi-codegen | OPN-027 | API handlers | P1 (start) |
| Extism vs custom ABI | OPN-065 | Plug-in host | P1 |
| wazero timeout cost | OPN-070 | Plug-in host | P1 |
| go-git shallow push | OPN-058 | PCD publishing | P1 |
| TagLib binding | OPN-121 | Music probing and tag writing | P2 |
| Change feeds: TVDB, TMDb | OPN-053 | (non-blocking) TV/movie refresh tuning | P1 |
| Change feeds: MusicBrainz | OPN-053 | (non-blocking) music refresh tuning | P2 |
| Change feeds: ComicVine, Hardcover | OPN-053 | (non-blocking) P3 refresh tuning | P3 |

**RDM-019** (SHOULD) Defaults marked for tuning (indexer budgets [OPN-004], download policy thresholds [OPN-012], book match threshold [OPN-029]) **SHOULD** be validated against beta telemetry or fixtures before the phase that introduces them exits.

### 6. Pre-release gates

The first public release requires every gate below, regardless of phase.

**RDM-020** (MUST) Legal review. A legal review **MUST** be completed before the first public release and **MUST** cover at least:
1. the fresh Cardigann engine and runtime-fetched definitions approach (D5b), including reproducing the v11 schema whose filter names and semantics were authored in Jackett (GPL-2.0-only);
2. fetched definitions and PCD data stored in the user's database and therefore in the user's backups (open-issues A2);
3. runtime fetching from the unlicensed Prowlarr/Indexers repository;
4. community anime and scene datasets with unverified licences (Fribb, Anime-Lists and similar), fetched at runtime and never embedded (MET-029). As of 2026-12-26 Fribb/anime-lists carries an ODbL-1.0 LICENSE file and Anime-Lists/anime-lists has none; the community scene-mapping repository does not exist yet;
5. licensing of third-party WASM plug-ins loaded in-process (combined-work question) and what the plug-in index may host;
6. AcoustID non-commercial application keys under AGPL-3.0 distribution;
7. Hardcover's clause on commercial use of user-owned data.
8. committing GPL-3.0 (Radarr) and GPL-3.0-or-later (Sonarr) test inputs and expected outputs into the AGPL-3.0 repository, and the notice form required when upstream test files carry no per-file notices and copyright lies with contributors per git history (D24 keeps them out until this item is decided);
9. whether test fixtures form part of the Corresponding Source of a published image;
10. whether short regexes and title-normalisation rules reproduced in `internal/domain/naming` and `internal/domain/releaseparser` need GPL attribution in the shipped binary's notices (they are attributed in any case);
11. third-party content embedded in upstream test files (captured indexer feeds, XEM and Plex data) and real titles in naming rows;
12. confirmation that fetching Arr fixtures at a pinned commit in CI, without republishing them, is not conveying;
13. whether a release may embed a snapshot of Dictionarry-Hub/database (PRF-015, OPN-062), whose only licence statement is `"license": "MIT"` in `pcd.json`, with no LICENSE file or copyright notice. Releases are network-only until this is settled; an upstream LICENSE file would unblock bundling.

_Status (2026-12-27):_ no review outcome is recorded yet. The repository is public and `image.yaml` publishes a publicly pullable development image on every push to `main`, and D42 does not treat those images as a public release; the review takes place after P1.

_Source: D5b; D20; D24; open-issues B12; design/acquisition.md §6.1 I1–I2; design/metadata-and-subtitles.md §6.1 items 4, 6; design/import.md §6.1 item 7; E2 fixture evaluation §3.3._

**RDM-021** (MUST) The legal review outcome **MUST** be recorded in `docs/decisions.md`, and any item it rejects **MUST** be removed or changed in the specification before release.

**RDM-022** (MUST) TVDB licensing. The project **MUST** apply for TVDB's free/open-source licensed tier before P1 implementation of TV metadata begins. _Source: D20; open-issues B9._

**RDM-023** (MUST) If TVDB refuses the licensed tier, TV **MUST** fall back to TMDb TV plus an episode-order mapping layer (TMDb episode groups, XEM's TVDB origin) so that scene, XEM and anime numbering keep working; a user-supplied TVDB subscriber PIN **MAY** still enable TVDB. _Source: D20; D3a verification note; design/metadata-and-subtitles.md §6.1 item 1._

**RDM-024** (MUST) Licence scan. `go-licenses` (or an equivalent) **MUST** be run over the final module graph, including transitive dependencies, and **MUST** report only licences compatible with AGPL-3.0 distribution; bundled native tools (ffprobe, fpcalc, alass) **MUST** be included in the check. _Source: D5; open-issues A6._

**RDM-025** (MUST) Project-registered keys (TMDb, TVDB, AcoustID, OpenSubtitles and others) **MUST** be registered by the project, attributed, and user-overridable; no key copied from another app may ship. Subtitle-provider keys are held by the host and passed to plug-ins at configure time, never compiled into modules. _Source: D3b; design/metadata-and-subtitles.md §6.1 item 2._

**RDM-026** (MUST) Source attribution (TMDb logo and disclaimer; TVDB, TVMaze, ComicVine and MusicBrainz links and notices) **MUST** be visible in the UI before release. _Source: D3._

**RDM-027** (MUST) The TVDB outcome of RDM-022 **MUST** be known before the P1 exit, and **MUST** decide whether P1 ships TVDB as canonical TV source or the RDM-023 fallback.

### 7. Deferred items

**RDM-028** (MUST) The following **MUST NOT** be part of P1–P3 scope unless re-planned in this file. Interfaces named in the "Kept ready" column **MUST** be preserved so that the item can be added without redesign.

| Item | Status | Kept ready | Source |
|---|---|---|---|
| Self-updater | Deferred until the core architecture is established | `apiVersion`/`minClientApiVersion` negotiation; server web UI fallback | D16; A7 |
| TheXEM, anime and scene-numbered series, IRC for TV | After P1 (D38) | XEM client and stored scene numbers; MET-022–024 | D38 |
| Tags and automatic tagging, movie collections, more import list types, log viewer, custom indexer definitions, IRC definition updates | After P1 (D41) | – | D41 |
| E-mail password reset, device and session revocation, custom roles | After P1 (D41) | Sessions and credentials tables | D41 |
| Desktop app, native packages, service installers | Low priority, unscheduled (D35) | Existing builds, while cheap to keep | D35 |
| Racing mode (library-less autograb) | Later phase, after P1 | IRC ingest, announce conditions and autograb rules in the extension schema, `kind=racing` downloads; budgets [OPN-008]; slot vs rule overlap [OPN-017] | D16; D20 |
| Tauri mobile apps | Later | Shared UI, native transport, device credentials, QR/deep-link pairing | D12 |
| Mobile push (APNs/FCM) | Not in v1; needs a hosted relay | Notification target interface; SSE resume; ntfy and similar targets | D20; B13 |
| Alternate TV orderings (DVD, absolute) | After v1 [OPN-044] | TVDB ordering stored per episode | design/library.md §6.2 Q7 |
| Passkeys (WebAuthn) | Later [OPN-020] | Identity table with multiple methods | design/identity-api-deployment.md §6 |
| OIDC back-channel logout | Later [OPN-024] | Sessions per identity | design/identity-api-deployment.md §6 |
| Jackett definition overlay | Later [OPN-001] | Multiple definition feeds with precedence | design/acquisition.md §6.2 Q1 |
| Prowlarr/Jackett/autobrr config importers | Later [OPN-005] | Tracker-native category keys | design/acquisition.md §6.2 Q5 |
| Recyclarr translator | Later [OPN-063] | Local patch layer | design/profiles.md §6.2 Q8 |
| PCD pull-request publishing | Later [OPN-057] | Publish pipeline | design/profiles.md §6.2 Q2 |
| Condition-level rename journal | Later [OPN-064] | Rename journal | design/profiles.md §6.2 Q9 |
| Declarative provisioning (GitOps) | Later [OPN-067] | Settings pinning | design/runtime.md §6 |
| Audiobookshelf and Stash metadata writers | Later [OPN-031] | `MetadataWriter` interface | design/import.md §6.2 Q4 |
| Hosted metadata cache | Later, optional | Per-kind provider interface | D3c |
| Per-slot subtitle profile override | Later, if asked for [OPN-049] | Subtitle profile reference | design/metadata-and-subtitles.md §6.2 Q4 |
| Binary plug-in ABI (for example CBOR) | Later, new ABI version [OPN-055] | ABI version in manifests | design/metadata-and-subtitles.md §6.2 Q10 |
| Subtitle provider waves 2 and 3, AI generation/translation | After P2 launch; wave 3 after solver capabilities are proven | Plug-in capabilities | design/metadata-and-subtitles.md §3.B11 |
| Profilarr user-ops importer, unmanaged-item adoption | P1 only if cheap, else later [OPN-061], [OPN-015] | Local patches; manual import from a path | design/profiles.md §6.2 Q6; design/downloads.md §6.2 Q9 |

## Flows

**Phase exit**
1. All deliverables of the phase are merged behind their module.
2. Each exit criterion is checked and its evidence (CI run, fixture report, spike result) is linked in the release notes.
3. Open items of the phase are either closed or explicitly carried forward in `15-open-items.md`.
4. If a criterion fails, the phase stays open; a criterion is only relaxed by a recorded decision.

**First public release**
1. P1 exit criteria hold.
2. Legal review (RDM-020) is complete and recorded (RDM-021).
3. TVDB outcome is known and reflected (RDM-022, RDM-023, RDM-027).
4. Licence scan passes (RDM-024); keys and attribution are in place (RDM-025, RDM-026).

**TVDB refusal**
1. TVDB refuses the licensed tier.
2. P1 TV metadata uses TMDb TV with the episode-order mapping layer (RDM-023).
3. Scene, XEM and anime numbering tests run against the mapping layer; a TVDB subscriber PIN remains an optional upgrade.

## Non-goals

- Dates and staffing: this file orders work and defines completion, not a calendar.
- Features not in D2's scope list (00-overview.md §2).

## Traceability

| Reference | Preserved | Changed (D19) |
|---|---|---|
| D2 phasing | P1/P2/P3 scope as decided | Groundwork made explicit (A17) |
| D8 | Corpora first, spike, then choose | Spike also measures attribute agreement (OPN-019) |
| D5b, D20 | Legal review before release | Scope extended to the D20/B12 items |
| D16 | Racing mode later, self-updater deferred | — |
