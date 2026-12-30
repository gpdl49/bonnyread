# Restructure contract (D37)

This contract covers the behaviour-preserving P1 moves before TV automation. [D34–D42](../decisions.md#d34-adult-content-removed-from-scope) take precedence over older requirements. [ARC-020–028](../spec/01-architecture.md#4-code-organisation), [PLT-023](../spec/12-platform.md#3-registration-and-process-lifecycle) and [R1–R8](../delivery-plan.md#stage-2-restructure) are the implementation references.

## Scope and mechanical rules

**RST-001** (MUST) Start R1 after T01 and T03. The evidence below is from the docs branch at `0b02dcd05c363bfc82e22f13fa90b09ac58e2735`. T03 owns adult-only table/field/test changes. All rows containing surviving identity, request, issue and metadata code apply to their post-T03 contents. Keep TMDb's adult-result filter and applicable ambiguity checks. Reconcile the file inventory and remeasure the allowlist and test baseline on the merged T03 tree before R1.

**RST-002** (MUST) Preserve existing Go-level and persisted behaviour. Keep transaction scopes, durable job identifiers and JSON argument shapes, dedupe keys, queue and schedule names, claim subjects, retry dispositions, settings keys/defaults, event names and audiences, Prometheus descriptors, embedded assets, API operation IDs and wire schemas. Preserve the as-built SQLite development paths and PostgreSQL coordination tests. Operator backups, one P1 replica, and the later features in D35–D42 do not justify deleting working paths in this move.

The inventory uses `go list -deps -test -json ./...` on macOS plus a Go AST pass over all source variants, imports, receiver declarations, selectors on `App` and its holders, and test declarations. The parser evaluator is a separate Go module. Reproduce both graphs. The file table records evidence for extraction ownership, including the transaction store. Selectors are lexical evidence. Tests that create an App, seed its state, call HTTP, depend on its package-private harness or assert multi-area effects remain integration tests. For each extraction, check method values, constructor and struct literals, embedded services and aliases, then compile and run the graph test.

**RST-003** (MUST) Keep `internal/app` as the constructor and lifecycle owner. Implement narrow constructors returning concrete services. Pass ordinary constructor parameters, function values or small consumer-owned interfaces. A service can expose transaction operations using `*store.Tx`. No service accepts `*app.App`, embeds the app, uses a locator, opens a transaction on behalf of a caller already holding one, or imports the API to reuse a response type.

### API adapter rule

R1 decouples the request constructor from App, then moves `httpapi` to `internal/api` and `requestapi` to `internal/api/requestadapter`. `cmd/bonnyread/api.go` calls the constructor using explicit interface arguments. Define `Backend` interfaces at the adapter, with the methods already called by its `requests`, `quotas`, `policies`, `discovery` and `issues` fields. Replace its `app.RequestResult` dependency with the API-side result envelope (body, ETag, replay flag) and map the domain result at the façade. Construct the staged notification adapter from narrow backend interfaces and retain its overrides. Keep `internal/api/gen` and the top-level `api` embedded OpenAPI package. Treat imports by app and command composition roots as the ARC-021 rule 4 exception. No reusable package imports app. Replace `requestapi.unserved` reflection with explicit operation composition or a generated operation-coverage test with the same completeness assertion. This check is separate from dispatch.

For **every** file below, pure transport code belongs in `internal/api` or `internal/api/requestadapter`. This covers generated `gen.*` request/response construction, wire pagination/ETag/problem formatting, `httpapi.Call/Reply` routing, and binding to handler interfaces. Where a file mixes transport and a transaction, retain one public façade method on `App` that delegates through API adapters, and extract the business unit using typed inputs/results. Convert only at the edge, including nullable-vs-absent distinctions, errors/headers that carry a committed result, principal/context extraction and idempotency replay. Move principal/target/grants, permission decisions and typed denial data into `domain/identity/access`, request-specific scope helpers into `domain/request`, and shared domain-owned error codes to the owning domain. The API maps these back to existing statuses/codes. Keep the current denial/audit timing. A platform service that needs a permission, audit callback or domain health input takes a function or data from composition. It does not import identity or the API.

### Shared state

| Current app fields | Owner and handoff |
|---|---|
| `store`, `server`, `stateDir`, `downloadDir`, `nodeID` | Composition passes store and immutable IDs/paths to owners. Preserve the server row and its current shared state via the existing guarded access or explicit read functions. |
| `files`, `adoption`, `rootMu` | One root/placement service shared by library, importing, naming and both kinds. Inject its existing capabilities and the same lock. Do not replace it with separate per-owner mutexes. Preserve title → subject → root ordering and close ownership. |
| `acquisition`, `irc`, `limits`, `queryMemo`, `budgetOverride` | Acquisition owns clients, watcher and memo/budget state. Inject configured limiter and test clock/budget. |
| `downloader`, `keepCompleted`, `keepFailed`, `clientSnapshots`, `torrent`, `blackholeOwner` | Downloads owns clients and snapshots. Inject storage/owner configuration once. Close through the same lifecycle owner. |
| `loopbackOnly`, `lan`, `localHTTPURL`, `localPairing`, `setupURLs`, `oidc`, `forward`, `mediaServers`, `auditRetentionDays`, `now`, `permissions`, `breachedOnlineURL` | Identity service owns cached identity state and clock. Composition owns the listener/controller. Pass the existing listener state and relevant clock functions to other areas. |
| `tvdb`, `tmdb`, `metadataGates`, `discoverer`, `tvAssembler`, `metadataValidators` | Metadata owns configured clients, cooldown gates and discovery. Pass typed source reads and refresh/application callbacks. |
| `scans`, `settingsPreview`, `profileDefaults` | Library owns watch/scan/probe state. Settings preview owns its client map with a local source enum. Profiles owns the seed flag. |
| `backups`, `observability`, `marker`, `integrityFailed`, `housekeeping`, `notifications`, `plugins`, `tailer{,Stop,Done}`, `node{,Stop,Done}`, `scheduler{,Once,Stop,Done}`, `draining`, `started` | Each platform service owns its runtime state. Composition owns start/drain flags, startup/teardown order and pre-open restore, and passes capability functions to services. |

## Package interfaces and transaction ownership

Names in the following table describe the service APIs. Operation names in code font identify the existing behaviour to carry across the boundary. The exported surface uses the minimum request/result values already needed by callers. When a legacy test has to use a concrete service, use an internal test constructor or a narrow fixture hook on that service. Keep HTTP and cross-process suites at app.

| Owner | Exposes | Requires and how to break the reverse dependency |
|---|---|---|
| `platform/store` and `platform/backup` | Open/close, SQL/ent and migrations, `Transact/Complete/CheckFence`, publish/tail, physical backup and restore primitives; backup service settings and queued archives | Backup receives root/config readers and an identity callback for `recoverSanitisedOwner`. Keep apply-restore before DB open, owner repair after opening. Put queued backup/application operations in `platform/backup/service` so store can keep importing the archive primitives without a cycle. Store shares neutral row values only. See storage split below. |
| `platform/notify` | Target CRUD/test, subscriptions, event registration, delivery, alert routing, template rendering and event catalogs | Inject audience lookup (identity, request, TV and PCD composition), outbound client factory and legacy/staged catalog views. Producers pass `contract.Envelope` and publish from the transaction. Keep `Store.OnPublish` and its in-transaction queue insert. |
| `platform/health`, `metrics`, `node`, `schedule`, `housekeeping`, `plugins` | Check/service registration, liveness and cluster metrics, node tools/queues/heartbeat, schedule definitions and updates, housekeeping tasks, plug-in lifecycle/trust/KV | Per-area modules supply domain checks/tasks and action timeouts. Root/backup/listener/client facts arrive as callbacks. Housekeeping receives the TMDb terms task from metadata. Put plug-in service wiring in `platform/plugins/service` above manager and the host package, which the manager imports. Plug-ins use the injected parser ABI function and registered provider factories. |
| `platform/httpx/settings` | Egress proxy and solver CRUD, validation and assignment primitives | API translates wire types and version errors. Acquisition, metadata and notify supply transport consumers. Inject audited unit-of-work or call the low-level CRUD in the caller's audit transaction. |
| `domain/identity` and `identity/access` | Auth, session and credential lifecycle, principal snapshots, scoped authorization, audit, local pairing, group assignments and scoped target reads | Needs ent/transactions, LAN status/control, outbound verifier clients, clock and OS peer identity. Separate policy values and target resolution from transport. For resource reads that would otherwise import library/TV/request, inject target and scope lookups or compute the target in the caller and pass it to access. |
| `domain/request` | Create/approve/decline/withdraw/retry, quota and slot rights, list/view, issues/comments, visibility, fulfilment worker | Uses access policy, request repository and provider facts. Owns kind-neutral discovery/result and fulfiller ports at the request boundary. Movie/TV supply implementations via app. A fulfiller accepts the original transaction and resolved scope; never imports the request service. Notification and metadata adapters receive typed query inputs. |
| `domain/acquisition` | Indexer config/caps, search, RSS and IRC ingest, fetch by managed ID, definitions, budgets, memo, backlog rules and search-intent dispatch | Needs HTTP/solver/session, outbound egress and downloader payload types. Expose kind-neutral results. Row admission and RSS insert use a kind evaluator/dispatcher interface owned here; movie and TV provide implementations. This avoids acquisition importing the kinds that already import it. Split settings and worker registration from the HTTP transport client in the same package. |
| `domain/evaluation` | Compile/prepare profiles for evaluation, facts, score/gate/rank, decision history, simulation | Reads typed profile, file/probe, delay, space and target facts selected by caller. Profile mutation invokes evaluation via input/validation functions. Evaluation imports pure condition/quality packages and a parser port, never the profile service. |
| `domain/profiles` | Quality/CF, sizes, delays, media settings and slot profiles; PCD pull/refresh/materialise/publish and presets | Needs store, audit policy, merge/validation, feed transport and artifact I/O. Inject `ResolveHolds` and preset applicators using the caller's transaction. Profiles never imports kind orchestration; keep shared predicate/quality subpackages below both services. |
| `domain/metadata` | Configured sources, attribution, validation, discovery and credentials, mappings, refresh planner/read APIs | Source providers and cooldown state live here. Refresh worker takes a kind-specific applying function/port, which uses the same existing plan/commit phases. Move TV refresh application behind that port. Keep TMDb image and terms cleanup behaviour. |
| `domain/downloads` | Select/check clients, reserve/add/observe, cleanup and poll, path maps, policy/seeding, staging and processing, target disposition and blocklist | Needs client/payload types, storage, shared transaction, initial job key and notification data. Takes typed re-search/fallback/import-start functions and candidate/target lookup inputs. Download policy never imports a kind or the importer. Import uses download state and transfers via typed interfaces. Keep blackhole publication and fenced external effects as-is. |
| `domain/importing` | Import policy, target placement, probing, safe transfer/release source, upgrade/retirement, recycle, metadata writer and import events | Uses placement, download handle, job fences and a library root/query port. Placement and journal primitives take immutable plans. Kind services implement catalogue settlement and matching, with the existing transaction or private I/O phase. Library scan consumes probe facts without taking a dependency on the import coordinator. |
| `domain/library` | Roots and validation, watcher/scans, probe cache, adoption, import lists, wants, file/subtitle projections | Needs storage/watch primitives, audit and access, and per-kind scan/fulfil hooks. The library owns root registration and scan transaction, passes `*store.Tx` and typed candidate data to the planning/commit hooks. Kind imports library or its smaller repo packages. Move the generic probe cache below naming and evaluation; keep network/provider calls outside the writer where they are today. |
| `domain/naming` and `domain/settingspreview` | Naming rules/previews, rename plan and apply, preview source clients | Naming needs roots, cached media facts and movie/TV render inputs, passed via functions/data. Preview parses settings and returns local model types; compose naming from those values instead of mutual imports. |
| `kinds/movie` and `kinds/tv` | Catalog ingestion/monitoring, targeted search/grab/release selection, kind import settlement, wire-neutral events and worker actions | Both use domain ports and platform runtime. Pass independent callbacks to the shared workflow dispatcher. Each kind imports only its own subpackages plus shared domain/platform. TV-only request plan/execution is registered into request's fulfiller port. |

### Transaction boundaries to preserve (ARC-023)

- Request admission/approval/fulfilment passes one `*store.Tx` through policy checks, quota accounting, intent transitions, slot/follow/monitor changes and the existing audit/outbox/job writes. Preserve the existing split between slow external lookup, atomic confirmation and deferred fulfilment, including retries, replay, committed error handling and requester visibility. Library import list fulfilment uses the same style of direct kind hook.
- A grab revalidates against the locked slot, updates decision/hold/target/download, and enqueues through `Queue.InsertTx` before commit. Existing torrent reuse/attachment, daily dates, TV pack reservation and side-effect fencing remain separate as in the current paths. RSS/IRC evaluation uses a direct hook when its work already shares the coordinator's transaction.
- On indexer and backlog edits, upsert/delete the owned schedule in the writer transaction. Treat node cadence, boot scheduling and health pruning as lifecycle actions. Store continues to select one physical SQL transaction plus its bound ent client for each unit.
- `store.Complete` owns River attempt/fence checks and completion. Preserve job key rechecks, resulting state, target/file/subtitle/sidecar writes, notifications and next job insertions in the same closure. Preserve private prep, journal and compensation boundaries for filesystem work. Retain event publication and audit `afterCommit` callback timing. `app.transact` currently collects cross-area audit rows. Replace with an injected wrapper plus explicit transaction-aware audit sink carrying the same records and after-commit callbacks.
- Profile refresh writes pins/materialised rules/conflicts with the existing transaction and resolves changed holds synchronously where required. Naming apply, import upgrade and scans continue to coordinate through the same root lock, file-key ownership and watcher suppression. A notification consumer can run after commit. Core mutation and dedupe remain synchronous.

### Store and generated code

`internal/platform/store/schema` is the single handwritten ent package. Prefix schema files based on the leading entity family's ownership (platform, identity, acquisition, downloads, library, metadata, profiles or request). Keep multi-entity files together where the entities share a family and split mixed files by their schema types. Preserve entity names, annotations, field and index names, migration versions, defaults, and backend storage rules. Generate with `go tool ent generate --target ./ent --feature sql/execquery ./schema` from `internal/platform/store`. Keep generated `ent` types in `platform/store/ent` (including runtime and migrations) and treat the generator as their only editor.

Ent schema dependencies must be cut before domain repos import the relocated store. Move `acquisition.{Limits,Caps,FacetState,Release,Outcome}`, `feed.{Report,Meta}` and `blackhole.{RootIDs,Baseline}` to `platform/store/model` with methods needed for the stored shapes, preserving field tags and enum encodings. Keep source aliases until callers move. Move any policy methods that need drivers to the drivers and pass/convert values at that boundary. `notify/contract` is already a platform wire contract. Schema, generated code, docs path references, embed locations, and Go generator flags move together. For the type relocation the normalized generated diff may show model qualifiers in addition to path changes. Compare schema descriptors and JSON round trips for old rows, and demand a byte-identical regen at the new tip.

| Store source family | Destination and seam |
|---|---|
| `store.go`, `sql.go`, `postgres.go`, migration support, `copy.go`, `backup.go`, `logical_upgrade.go`, `movie_migrations.go`, `watch_notify.go`, `changelog*`, `ephemeral*`, `jobrecords*` | Platform store. Keep all backend portability, upgrade SQL and legacy job JSON rewrites together with their tests. Preserve the hooks required by populated upgrades; live movie code is not the owner of historical migration steps. |
| `pcd*.go` | `domain/profiles/pcdstore`. Convert `(*store.Tx)` methods into functions taking `*store.Tx` or repo receivers with explicit tx arguments. Pull merge/validate/condition reads into this sibling; separate service from repo. Cross-area tests in the exit CI suite move with fixtures by responsibility. |
| `user_request*.go`, `request_policy*.go` | `domain/request/repo`. Move admission/row state and quota/rights transaction functions together. Put common request values in `domain/request/model`, with aliases on the old path during transition, to avoid repo importing its service. Movie-specific eligibility or follow/slot changes take the same tx via fulfiller hooks. |
| `intent*.go`, `exclusion.go`, `importlist*.go`, `retraction.go` | `domain/library/repo`. Request delegates to these cross-kind catalogue functions via lower repo or a consumer interface. Preserve cascades and predicates. |
| `metadata_docs*.go`, `metadata_refresh.go`, `tvdb_airing*.go`, `tvdb_country_zones.go`, `tv_scene*.go` | `domain/metadata/repo`. XEM-side numbering type and reader stay in the metadata subtree. Move the catalogue update through existing verified snapshot/tx boundaries. No XEM activation. |
| `movie_catalog.go`, `movie_catch_up.go`, `movie_files.go`, `movie_view.go` and same-family tests | Movie catalogue repository. Place row projection and slot predicates shared by library/metadata in `domain/library/repo`. Place movie-only materialisation (`CreateMovie`, `RefreshMovie`) in `kinds/movie/catalog`; expose its needed functions via caller-owned ports. |
| Remaining `tv*.go` except backend and migration tests | `kinds/tv/catalog` for ingestion, follow/monitoring, acquisition, search and packs; `domain/library/repo` for shared file/slot reads. Repository methods used from metadata, request, downloads or library enter through caller ports. Move `tv*_*migration_test.go` and all migration fixtures with platform schema tests. |
| `download_phase*.go`, `downloads*.go`, `blackhole*.go` | `domain/downloads/repo`. Blackhole CAS, fencing, install hooks, file identity and OS variants move together. `import_outcome*.go` follows `domain/importing`. Keep cross-area row transitions on the caller's tx. |
| `test_catalog.go`, `storetest`, migration and conformance fixtures | Platform test harness stays neutral. Move existing platform tests that need domain packages to the owning domain (matching their repo) or app integration suite, with qualified calls to the real store. Platform cross-process tests exercising the runtime composition belong in app. |

Store moves use repo functions around the existing `*store.Tx` and `*store.Store`. R2 can relocate the directories with allowlisted edges. Each cleanup PR removes edges once consumers are migrated. Temporary compatibility wrappers live at the higher caller or old flat path and never reintroduce a retired edge.

## Split source assignments

The bold path reference is the source stem in §App file inventory. The default destination owns declarations left after the listed exceptions and the common API adapter rule. When moving a method on `attempt`, convert it to a service operation taking a small job execution value or its exact inputs. Put the job envelope in `domain/downloads/workflow` so consumers can share the durable argument type without importing a dispatcher. Where a service only needs enqueueing, inject an exact operation function instead of the job struct.

| Source | Secondary destinations and declaration boundaries |
|---|---|
| **app.go** | `platform/registry` gets module collection/binding extracted from `setup`. Service fields transfer as in Shared state. `downloader` goes to downloads, `mediaRoots` to importing/placement, backup forwarding to backup, event reads to store. Keep `Config`, `Open`, `setup`, `Start/Stop/Close`, `Ready/Drain` in app and preserve bootstrap sequencing. |
| **audit.go**, **auth_bootstrap.go**, **auth_targets.go** | Audit record/write/prune and identity authorization stay in identity. Keep audit transaction plumbing usable by all owners via injected closures. Move setup URL printing/listener and browser-facing response construction to app/API. Move resource-neutral principal/target conversion and permission checks to `identity/access`. Put request-denial translation in the API request adapter, and expose typed target readers for SSE visibility without importing HTTP. |
| **autograb.go** | Move common candidate and pure check helpers to evaluation. Split `addAutograbWorkers` into independent movie and TV module registration. Movie owns slot locking, hold/resolve and promotion. |
| **backup_jobs.go** | `recoverSanitisedOwner` moves to identity. Archive args/worker, import/staging metadata and spool cleanup stay in backup. |
| **changelog.go** | Cursor and transport visibility projection plus `SubscribeEphemeral` HTTP-facing adapter go to API. Tailer, cursor-neutral reads and ephemeral subscription primitive stay in store. Keep event coalescing and delivery limits. |
| **commands.go** | `workArgs`, action/queue selection, `enqueue`, and job state lookup data move to `domain/downloads/workflow`; `publishChange` to store. `monitorMovie`, `createSearch`, `grab`, `startGrab`, `movieTargetAttached` and `reindex` go to movie. Domain list/search functions go to catalog, downloads and acquisition respectively. The API keeps `Execute/execute/mutate` routing and reply/pagination/job body rendering, using injected backend functions and the existing atomic/idempotency runner. Composition binds them. |
| **discovery.go** | Metadata owns `Discover` and provider queries. Move HTTP policy, required-term checks that produce wire errors, and response projections to API. Provider-facing calls accept metadata query values. |
| **download_policy.go**, **download_processing_api.go**, **download_staging.go**, **download_targets.go** | `tvPolicyFailed` and kind-specific re-search/promotion branches in `requestTargetRedownloads` and `RedownloadDownloadTarget` go to the appropriate kind. Move per-kind target facts out of `processingJobArgs` and the staging target-selection branches into kind callbacks. Shared failure/processing/staging decisions and tx helpers stay in downloads. Content checks consume a media kind and existing import reason policy values. |
| **health.go**, **housekeeping.go** | App retains the config-driven check/task selection until owner modules register each contribution. Domain task bodies follow their owners (`downloads.staging`, PCD GC, TMDb terms, recycle bin and evaluation history). `platformChecks` core checks stay in health, sources such as `expiringServiceKeys` and `probeWaitingImports` register through owner-supplied hooks. Keep observability composition and check construction involving node/notify in app. Move cluster gather to metrics. Pass check objects and trigger channels to health. This avoids health importing its node and notification consumers. |
| **import_lists.go**, **import_lists_api.go** | Keep worker, provider handling, list scheduling, intent and exclusion transactions in library. `fulfilListMovie` and `fulfilListSeries` are movie and TV capabilities respectively. Move kind dispatch from `fulfilListIntent` to explicit app wiring against the library port. Registrar registers the one sync worker. |
| **import_sample.go**, **import_targets.go**, **import_transfer.go** | Shared probing, refusal, destination and transfer steps stay in importing. `placeTVTargets`, `recordTVTargets` and `releaseTVSource` move to TV; `planMovieSlot`, `placeMovieTargets`, `recordMovieTargets` and `releaseMovieSource` move to movie. Inject the kind-specific planner for shared extra-target code and retain current finish/cleanup order. Probe cache and timeouts are shared through library/probe interfaces. |
| **indexer_jobs.go**, **indexer_search.go** | Acquire, memoise, collect/record RSS and fetch in acquisition. `indexerEvaluateWorker.Work` keeps the transaction/backlog mechanics with acquisition and delegates movie/TV candidate handling to separate kind functions. Move the targeted movie ranking/offer handling from the search loop into the movie evaluator. TV targeted methods stay in TV. Keep the registered retired automatic worker inert. |
| **lan_access.go** | `AttachLAN` and `LANController` plus listener operations stay in app/cmd. Identity reads loopback state and exposes access policy; API owns LAN body projection. Keep the existing controller lock and response URL behaviour. |
| **library_adoption.go**, **rootfolder.go** | Library owns root reservations, validation and filesystem confirmation. Movie lookup/monitor within `resolveAdoptionProposals` and `confirmLibraryAdoption` goes through movie ports. Any TV root bootstrap/placement assumptions are passed through the TV path, preserving root-lock and audit order. |
| **library_keys.go** | `workTitle` and action-to-key selection in `holdLibraryKey` belong to `domain/downloads/workflow` with kind-specific title resolution injected. Keep shared job-key acquisition, root/title/extract keys and fences in importing/jobkey. Pack keeps its existing key name via `holdPackTitle`. |
| **mapping_datasets.go**, **metadata_refresh.go**, **metadata_sources.go** | Source and mapping loaders, policy, source health checks, worker planning and binding stay in metadata. TV ingestion projection (`projectSceneMappings`, `tvRefresher`, `trackTVSeries` and TV application under `runRefresh`) enters via TV callbacks; keep `tvassemble` as a metadata provider normaliser. Composition chooses loaders and outbound cache lifetime. |
| **media_settings.go** | Keep save/read settings in profiles. `resolveMovieHolds` goes to movie, TV-specific hold and slot selection behind TV port. `resolveKindHolds` dispatches the registered callbacks inside the caller's transaction. |
| **naming_preview.go**, **naming_rename_plan.go** | Rendering and collision planning stay in naming. Move the movie and TV entry selection/render-input collection (`movieRenameEntries`, `tvRenameEntries`, `namingTVFile`) to their kinds behind naming providers. Return typed entries instead of letting kinds mutate `gen.RenamePlan`. API maps output. |
| **notification_events.go** | Keep `setupNotifications` bindings in app. `notificationAudience` and its TV/request/PCD/issue branches call owner lookups passed by composition. `notifyDownload` and downloaded-file lookups move to downloads; notify platform handles the supplied envelope. |
| **outbound_http.go** | Egress proxy/solver CRUD and validation stay in platform HTTP settings. `outboundIndexer`, indexer outbound assignment and driver rebuild go to acquisition; notification assignment goes to notify. App's teardown invokes each owner's close hook, including metadata caches, in the existing order. |
| **profile_eval.go**, **profile_preset_apply.go**, **profile_tests.go** | Evaluation owns compile, verdict, ranking and simulation. `loadMovieEvaluation`, `movieEvalTarget` and `automaticWanted` move to movie, with kind-neutral evaluation state shared through the evaluation package (TV uses it). Naming and media setting preset application uses owning services with the same tx/audit inputs. Profiles loads preset sources and owns PCD records. API projects `evaluationBody` and report types. |
| **probe_facts.go** | Keep `cachedProbe` in library/probe. `probeFacts` and incumbent enrichment go to evaluation. `namingMediaInfo`, `fileMediaInfo` and their audio/language helpers go to naming. Both consume the same cached facts. |
| **request_discovery.go**, **user_request_approval.go**, **user_request_external.go**, **user_request_tv_search.go** | Request owns scoped external-target reads, admission and status transitions. Split `fulfilRequestedMovie` into movie, `fulfilRequestedTVScope`, `fulfilRequestedEpisode`, `monitorRequestedEpisode` and request TV queue/search translation into TV. Keep `approveAndFulfil`, `fulfilApprovedRequest` dispatch and retry/outbox logic in request; call hooks with the same transaction. Resolve provider lookups via metadata input ports. |
| **scan.go**, **scan_api.go** | Library owns watcher lifecycle, enqueue, `runScan`, `finishScan`, `applyScan`, extras and unmapped rows. `movieScanCatalog`, `tvScanCatalog` and per-kind apply/link/missing/notify branches move into kind scan callbacks. `scanEventVisible` becomes an API observer calling access predicates with scope computed from library reads. Preserve automatic followups, suppression and watcher keys. |
| **schedules.go** | Platform owns lifecycle and `kindOf` semantics. RSS schedule helpers go to acquisition. `backupScheduleDef` goes to backup; `healthSchedules` goes to health. App calls per-area module registration and startup collectors for `systemSchedules` while preserving ordered fixed definitions, health prune/ensure, download poll/backlog/RSS sync transaction and node cleanup. |
| **settings_preview.go** | Composition constructs providers; domain client loads preview values. API translates source enums and response. Naming receives the preview service through a narrow read port. |
| **torrent_seeding.go** | Shared tracker policy, callbacks and retention run in downloads. Kind-specific `requestRedownload` and `libraryShares` lookup branches are supplied by movie/TV; keep current slot scope and queue insertion. |
| **tv_autograb.go** | TV retains matching, commit/promotion and TV pending resolver. Shared pending-job binding (currently `addAutograbWorkers` in `autograb.go`) becomes two module contributions. Shared grab candidate value and pure comparison helpers in `autograb.go` go to evaluation; movie-specific decision/hold and fallback stay in movie. |
| **upstreams.go** | App keeps `setupUpstreams`, pair/config validation, default directory resolution and explicit construction. Move `unconfiguredDownloader` to downloads and the appropriate driver health checks there or to acquisition, using owner capabilities. |
| **workflow.go** | `worker`, `attempt`, `Timeout`, `workflowTimeout`, `workSubject`, `run` and `complete` become the common dispatcher and job execution in `domain/downloads/workflow`; split `inspectPayload` into importing. Movie keeps its search/download/plan/import/reindex and catalogue writes. TV/pack timeouts and action handlers enter via registered functions. Pass the dispatcher's fence and key ring through untouched. |

## Registrar and module interface

**RST-004** (MUST) R1 introduces `internal/platform/registry` with the module shape in ARC-025. `App.setup` constructs an ordered list of explicit modules with typed dependencies. R1 can use app-owned legacy module adapters. The registrar collects definitions and validates duplicates and cross-references before binding and before any lifecycle goroutine starts. Keep current configuration gates and startup/teardown order. Each extraction transfers its module with its implementation. Registration retains the current append order where observable.

```go
type Module interface {
    Name() string
    Register(*Registrar) error
}

// Package function because Go methods cannot declare their own type parameters.
func Job[T river.JobArgs](r *Registrar, worker river.Worker[T], opts JobOptions) error
```

Use a typed registration closure bound to `river.AddWorkerSafely` and derive the stable kind from `T.Kind()` as River does. `JobOptions` carries existing scheduler enrolment (`*schedule.Kind`, nil for a job that should not be scheduled), additional queue requirements and optional health timeout introspection. Validate that the schedule kind matches the River type. Retain `JobArgsWithInsertOpts`, per-submission options, dynamic worker timeouts and existing per-action defaults as authoritative. Share timeout evaluation with `health.JobsCheck`. Derive queue configuration from the registered contributions plus explicitly declared node queues, retaining default and I/O lanes and current worker counts. Freeze once before starting workers, scheduler, health, watcher or plug-in loops. Reject late definition mutation. Report errors with module name, registration class and key. Catalogue readers get copies or immutable views. Avoid `init` registration. Within an extraction, keep user settings and existing database rows authoritative.

| PLT-023 operation | Current mechanism and proposed contract |
|---|---|
| `Job` | River typed worker registrations, some grouped by area, plus separately enrolled scheduler kinds. Preserve River interfaces through the generic package helper above and keep scheduler kind enrolment explicit. Keep `first_live` as one multiplexed worker with existing embedded action names/JSON fields, queues, health timeouts, attempt limits and subject/key ownership. Move action implementations to kinds without registering two workers under the same kind. Keep `indexer_automatic_search` as an inert worker for already persisted jobs. |
| `Schedule` | `schedule.Def` carries arguments, interval/cron, timezone, jitter, overlap, owner, affinity, disabled and boot flags. Register fixed definitions with typed default and bounds in `schedule.Kind`; preserve state/modification behaviour of `EnsureSystem`. Dynamic families require an explicit bootstrap/reconcile callback and live tx-scoped update path. They remain data updates beneath a frozen registry. Preserve pruning order including retired keys. |
| `Event` | `notify/contract.Types` and `StagedTypes` define event IDs, authority and schema refs. Template defaults and transport validation live in notify. Register current event descriptors with an unchanged schema ref, audience callback and template set/version where defined. Keep existing first-live/staged views and `notification.test`'s special path. Separate notification event descriptors from change-log topics and ephemeral publication. Retain `notify.Options.OnDiscard[request_fulfil]` with a typed transaction hook. |
| `Settings` | ent settings rows and generated DTO validation are the current contract. Register namespace descriptors pointing to existing typed readers and settings endpoints. Defer reflected form generation and any new key/namespace migration; amend PLT-023 to allow a descriptor for an existing typed store. Keep env/config precedence as built at the D37 baseline. |
| `Health` | `setupHealth/platformChecks` assemble checks before `health.New`. Register actual `health.Check` objects (ID, scope, interval, triggers, run) and existing conditional checks. Preserve readiness versus domain-health divergence and admin issue scopes. |
| `Housekeeper` | `housekeeping.Registry.Register` uses `Task{Name,Timeout,Run}`. Register the full task, including result and timeout. Keep its parent/task kinds and per-task keys. |
| `Provider` | Native driver map, indexer/client/provider switches and notification target adapters are static. WASM artifact approval/loading/trust is a separate `plugins/registry` and `manager` today. Use explicit typed factory declarations per category over a common registry. R1 binds existing factories as-is. At ARC-028 cutover, the WASM adapter resolves through the same category interface. Freeze provider factory definitions; keep approved/enabled plug-in instances reloadable through a replaceable runtime instance snapshot. Runtime reconciliation cannot mutate definitions. Restrict this move to existing exercised capabilities. |
| `Metrics` | `metrics.Default`, `metrics/series.Register`, cluster collectors and the `metrics/platform.go` event-log-lag `init`. Register descriptors/collectors explicitly against one node and one cluster registry as currently exposed. Preserve default/test metric access during migration. Keep names, labels, buckets, help/type and scrape scope. Let Prometheus registration errors surface at bootstrap. |

### Worker and schedule ledger

Read `App.setup`, `indexer_jobs.addIndexerWorkers` and its nested `addAutograbWorkers`, `schedules.newScheduler/systemSchedules/setupSchedules` and the package worker builders for the snapshot. This is the worker ledger (kind strings, including retired compatibility work).

| Owner | Worker kinds |
|---|---|
| Shared workflow | `first_live` |
| TV/TV pack | `tv_import_recovery`, `tv_pack_submission`, `tv_pack_import`, `tv_pending_resolve` |
| Movie | `pending_resolve` |
| Notify | `event:notify.route`, `notify.deliver`, `alerts.tick` |
| Health and housekeeping | `health.run`, `health.prune`, `housekeeping.run`, `housekeeping.task` |
| Identity, backup, request | `audit_prune`, `login_throttle_prune`, `backup_archive`, `request_fulfil` |
| Acquisition/backlog | `indexer_dispatch`, `indexer_rss`, `indexer_caps`, `indexer_evaluate_rss`, `indexer_automatic_search`, `backlog_rule`, `search_queue_dispatch`, `definitions_update`, `definitions_follow` |
| Metadata | `mapping_dataset_update`, `mapping_datasets_follow`, `metadata_refresh_plan`, `metadata_refresh` |
| Profiles | `pcd_sync`, `pcd_preview`, `pcd_schedule`, `pcd_defaults`, `pcd_publish`, `pcd_add_extension` |
| Downloads | `download_client_poll`, `download_orphan_cleanup`, `client_action` |
| Library | `import_list_sync`, `library_scan` |

Fixed keys (in current insertion order) are `system:housekeeping`, `system:notify.alerts`, `system:indexer.dispatch`, `system:tv.import_recovery`, `system:library.scan`, `system:audit.prune`, `system:login_throttle.prune`, `system:pcd.schedule`, `system:search_queue.dispatch`, `system:import_lists.sync`, `definitions.update:autobrr`, `system:definitions_follow`, `system:mapping_datasets_follow`, `system:metadata.refresh_plan`, `system:downloads.orphans`, `system:pcd.defaults`, and conditionally `system:backup`. Fixed definitions include disabled rows (profile defaults off and PostgreSQL backup) where currently emitted. Dynamic definitions are `health:<checkID>`, `dlclient.poll:<id>`, `backlog:rule:<id>`, and `rss:indexer:<id>`. Keep the retired key deletion for `system:indexer.automatic`. Preserve registration for the full `newScheduler` kind list even where a worker has no seeded schedule. For each definition copy `SpecKind`, `Spec`, `TZ`, `Args`, `RunOnStart`, `JitterPct`, `Overlap`, `OwnerType/ID`, `NodeID`, and effective queue/priority/attempts/uniqueness. Verify the RSS IRC multiplier and the backlog minimum interval. Test idempotent boot and clean node-schedule deletion on both DB backends.

## Dependency test and initial exceptions

**RST-005** (MUST) Add a Go test in `internal/app` with checked-in sorted exception data. It shells out to `go list -deps -test -json ./...` at the module root, reports errors, and checks direct imports from `Imports`, `TestImports`, and `XTestImports`. Resolve `ImportMap` and synthetic test variants to their actual source importers. Keep the edge class (production or test), check outgoing edges of external test packages against the tested package's layer, and omit test mains and self-edges. Derive this from package metadata rather than grepping source at CI runtime. Walk the nested evaluator module explicitly. Run under Check with Linux test and race variants, and a platform/tag matrix using `go list` for Linux, macOS, Windows and supported feature tags including `webui`. Add a `!p3` feature-tag lane when the first phase-3 module exists. Use the union of edge sets when checking for stale exceptions. Add fixture cases for each prohibited direction, generated imports, same-kind subpackages, test imports and the cmd/app exceptions.

During transition resolve flat names to the layer in the package inventory, then to actual current names after each move. Normalise exception identity to the target package pair and edge class, with canonical old-name aliases explicitly removed once a move lands. Platform includes handwritten and generated ent, and has no outgoing domain/kind/API/app edges. Domain cannot import API/kinds/app, and Go enforces acyclicity. Kinds can import their own subpackages but cannot import other kinds or the concrete API/app. API must consume kind behaviour through input interfaces and cannot import a concrete kind package. Internal API packages can import each other and the top-level schema embed. Only command/app composition roots can import API; only command roots can import app. External modules and stdlib are outside the layer graph. Treat new unknown flat packages as failures rather than as permissive roots. Keep the existing app package as a composition exception during extraction; require each extraction's exported service to satisfy the destination rules on entry. Temporary flat-to-moved imports resolve through the explicit alias table.

Compare observed violations with the checked-in list both ways. Report missing entries as a failure until removed. Add a Check step comparing exception IDs to the target branch (or dispatch baseline) and failing on any addition, independent of count. Keep exceptions as exact triples, not path prefixes. Capture and review all test-only additions from target OS before sealing R1 and reconcile against T03's final tree. A removed edge cannot be reintroduced by moving either endpoint or changing a test import to production. End R8 with zero. For a revert that would restore a violation, revert the whole dependent stack in a single rollback with the matching historical architectural gate and completed Check; never extend the active exception list as routine forward work.

The list below is from the target projection of package-level imports at the pinned commit. A package with both test and production entries declares the import in both. Raw Go-list graph and all-source AST results were compared to identify the separate eval module and tagged sources. Splitting App is enforced at extraction by the adapter rule (its composition imports are outside the exception list).

| Source | Import | Class |
|---|---|---|
| `internal/credentials` | `internal/metadata/tvdb` | test |
| `internal/health` | `internal/nzbfast` | test |
| `internal/housekeeping` | `internal/metadata/tmdb` | production |
| `internal/housekeeping` | `internal/metadata/tmdb` | test |
| `internal/httpx/settings` | `internal/acquisition` | test |
| `internal/metrics` | `internal/acquisition` | test |
| `internal/plugins` | `internal/releaseparser/movie` | production |
| `internal/plugins` | `internal/releaseparser/tv` | production |
| `internal/requestapi` | `internal/app` | production |
| `internal/requestapi` | `internal/app` | test |
| `internal/settingspreview` | `internal/httpapi/gen` | production |
| `internal/settingspreview` | `internal/httpapi/gen` | test |
| `internal/store` | `internal/acquisition` | test |
| `internal/store` | `internal/app` | test |
| `internal/store` | `internal/downloads/blackhole` | production |
| `internal/store` | `internal/downloads/blackhole` | test |
| `internal/store` | `internal/downloads/policy` | test |
| `internal/store` | `internal/evaluation/cftest` | production |
| `internal/store` | `internal/evaluation/cond` | production |
| `internal/store` | `internal/evaluation/cond` | test |
| `internal/store` | `internal/httpapi` | test |
| `internal/store` | `internal/httpapi/gen` | test |
| `internal/store` | `internal/library` | production |
| `internal/store` | `internal/library` | test |
| `internal/store` | `internal/metadata/xem` | production |
| `internal/store` | `internal/metadata/xem` | test |
| `internal/store` | `internal/placement` | test |
| `internal/store` | `internal/profiles/merge` | production |
| `internal/store` | `internal/profiles/merge` | test |
| `internal/store` | `internal/profiles/pcdcodec` | production |
| `internal/store` | `internal/profiles/validate` | production |
| `internal/store` | `internal/profiles/validate` | test |
| `internal/store` | `internal/request` | production |
| `internal/store` | `internal/request` | test |
| `internal/store/ent` | `internal/acquisition` | production |
| `internal/store/ent` | `internal/acquisition/cardigann/feed` | production |
| `internal/store/ent` | `internal/downloads/blackhole` | production |
| `internal/store/ent/schema` | `internal/acquisition` | production |
| `internal/store/ent/schema` | `internal/acquisition/cardigann/feed` | production |
| `internal/store/ent/schema` | `internal/downloads/blackhole` | production |
## D37 parser contract

**RST-006** (MUST) Introduce one engine interface in `internal/domain/releaseparser`. Keep the Arr implementations under `arr/movie` and `arr/tv`, with `arr.Engine` as the only production adapter importing both. Composition constructs one engine and passes it to evaluation, scan/TV import planning, naming, backlog and the plug-in ABI adapter. Preserve the typed errors, result shapes and zero/nil distinctions that callers rely on. Keep test corpus projections in their harness and use the same interface there. A new engine can implement the same contract without selecting an engine by media kind at every caller.

```go
type Engine interface {
    ParseMovie(title string) (MovieRelease, error)
    ParseMovieFolder(name string) (MovieRelease, error)
    ParseMoviePath(path string) (MoviePathRelease, error)
    ParseTV(title string) (TVRelease, error)
    ParseTVPath(path string) (TVPathRelease, error)
    ParseTVAttributes(title string) (TVAttributes, error)
    ParseTVLanguages(title string) ([]string, error)
    MatchTVSingleEpisode(release, seriesTitle string, season, episode int) bool
    MatchTVDailyEpisode(release, seriesTitle, airDate string) (offset int, ok bool)
    MatchTVCoverage(release, seriesTitle string) (coverage Coverage, offset int, ok bool)
}
```

| Contract | Evidence and required result fields |
|---|---|
| `ParseMovie` | Backlog reads `Attributes.Group`, naming preview reads source/resolution/revision, scan reads quality, evaluation/facts/simulation use structure and attributes, and WASM returns the full result. `MovieRelease` retains `Title`, `AlternateTitles`, `Year`, `SecondaryYear`, `Editions`, `IMDbID`, `TMDbID`, `Attributes`, `Rejected`. Retain `Rejected` with yearless/attribute observations rather than converting it to an error. |
| `ParseMovieFolder`, `ParseMoviePath` | `MovieFacts` selects by `Hints.Entry`. Path result embeds `MovieRelease` and exposes `Name`; retain filename/parent fallbacks and errors. |
| `MovieAttributes` | Preserve `Source`, `Resolution`, `ResolutionInferred`, `Modifier`, `Codec`, `HDR`, `Languages`, `Multi`, `Group`, `Revision`, `Hash`, `HardcodedSubs`, `Obfuscated`, `Extra`, `Episodic`. `Revision` keeps `Real`, `Version`, `IsRepack` with current JSON tags. |
| `ParseTV`, `ParseTVPath` | Evaluation/facts and simulation use title, normalized name, season/date/episode; library scan uses path fallback. WASM returns full `TVRelease`. Retain `Title`, `AllTitles`, `Year`, `Seasons`, `Episodes`, `AbsoluteNumbers`, `SpecialAbsoluteNumber`, `AirDate`, `AirDatePart`, `FullSeason`, `PartialSeason`, `SeasonPart`, `SeasonExtra`, `SplitEpisode`, `MiniSeries`, `Special`, `SubGroup`, `Hash`, `Tokens`, `Name`. Keep `MultiSeason()` and `PossibleSpecial()` on the result. `TVPathRelease` embeds the TV result and has its own `Name`. |
| `ParseTVAttributes`, `ParseTVLanguages` | TV corpus projections use Sonarr quality/revision/group and language separately from structure. `TVAttributes` contains `Quality{Source,Resolution,Modifier}`, `Revision`, and `Group`. Existing evaluation also deliberately calls the movie attribute parser on the TV suffix or normalized name. Preserve that choice and the offset semantics. |
| `ParseTVRelease` | Added in R3b. Returns TV structure and attributes together, including the attributes of a name without episode numbering. |
| `MatchTVSingleEpisode`, `MatchTVDailyEpisode`, `MatchTVCoverage` | Evaluation's episode/coverage gates, imported-file matching (`tvimportplan`) and season search need exact policy. `Coverage` has `Season`, `Episodes` (nil when full season), `FullSeason`. Keep strict single-coordinate matching, daily date string and the byte offset into the supplied release used for quality and ambiguity checks. |

Keep the existing sentinels (`ErrNotParsed`, invalid/malformed/too-long and timeout cases) distinguishable through `errors.Is`. Preserve the Arr family's input cutoff, rejection/fallback rules and output projection, including TV's reversed title, path wrapper names, and nil-vs-empty behaviour in the WASM JSON result. Move engine-neutral results and sentinel errors below Arr internals. Keep the Regexp2 time budget in the Arr engine. The existing `plugins/hosttext.go` hostcall can accept `func(kind, title string) (any, error)` in its platform host config without importing the domain interface. The app adapter marshals the existing shape, preserves empty kind as TV, and keeps the existing invalid-kind reply. Test standalone host configurations with a fake parser and run the real Arr ABI contract test from app. Reject production imports of engine packages outside the adapter, and separate corpus and engine-specific implementation tests.

Run a parameterized contract suite for each engine on `testdata/release-parser/{movie,tv}.json`, path/folder/rejection/fuzz seeds, `floors.json`, `sonarr-floors.json` and `attribute-agreement.json`. Obtain the pinned Arr exports through the existing private `scripts/fetch-parser-corpora` lane. Reuse the evaluator's corpus case IDs, `Hints`, `Facts` projections and per-axis agreement output. Preserve checked-in `arr-provenance.json`, `arr-results.json` and `arr-exceptions.json`. For a second engine, run the same tests twice (Arr and candidate), compare per-case structure/attributes, error outcome, daily/episode/coverage gate and observed app decisions on the same fixtures. Report every deliberate candidate difference by case ID, entry mode, axis, expected/observed and reason. Review each change without altering the Arr floor or adopting the candidate during D37. Update the evaluator module path, relative replace, fixture path resolution, Check corpus working directory and fuzz invocations in the same move. Retain the existing parser attribution/licence evidence.

Measure a full page offline in `BenchmarkRSSPageParse`. Use a checked-in synthetic or permitted recorded fixture with the measured number of titles matching the configured full page limit (include ordinary film, TV, daily, pack, rejection and malformed cases with documented proportions). Decode the fixture and extract titles before `ResetTimer`. One iteration processes every title in input order using the same entry points the chosen RSS evaluation path uses, including TV matching/attribute parsing for that fixture's targets. Keep result consumption outside compiler dead-code elimination. Disable result memo reuse across iterations. No HTTP, database, logs, enrichment or XML decoding in the timed region. Also measure one first pass in a fresh process separately from warm repeated passes. Report titles/page, fixture digest, Go version, OS/arch/CPU, engine version, `GOMAXPROCS`, median and spread across at least five runs, `ns/op` per page, `ns/title`, `allocs/op`, `B/op` and failures. Example invocation once implemented:

```sh
GOMAXPROCS=1 go test ./internal/domain/releaseparser/contracttest \
  -run '^$' -bench '^BenchmarkRSSPageParse$' -benchmem -count=5
```

Compare the Arr baseline before and after injection on the same host/build with the same inputs. The existing `bonnyread_evaluation_parse_seconds` measures individual evaluation stages. Keep its boundaries and label set intact.

_Result (2026-12-30):_ injection has no measurable cost. Medians of five runs with 100 titles per page and `GOMAXPROCS=1`, on one AMD EPYC 9V74 runner with Go 1.27.0 on Linux/amd64. Direct is `a6ea270e` and injected is `7578779a`. Every run had the five expected parse failures per page. The fixture's SHA-256 is `0e928393b4af5e15fdfcaa7dddee4e6a21ca523a7703e3bb76fd0db3ad571173`.

| Run | ns/title, median (range) | B/page | Allocations/page |
|---|---:|---:|---:|
| Direct, fresh process | 398,888 (395,289–407,170) | 4,861,680 | 45,833 |
| Injected, fresh process | 397,881 (393,867–401,579) | 4,861,680 | 45,833 |
| Direct, warm | 386,513 (383,034–388,892) | 3,939,540 | 44,366 |
| Injected, warm | 384,624 (383,840–385,840) | 3,939,540 | 44,366 |

## Delivery sequence

**RST-007** (MUST) Land each numbered substep as a buildable and individually revertible PR with a completed Check before its dependent merges. Use the file owners below to parallelize preparation. Only the integrating owner edits `app.go`, shared adapters, SQL/ent generation, the common Go graph test or CI entry points for a substep. Other workers can prepare service files, mocks and fixture changes in isolation. Rebase and rerun the affected checks after an integration change. Every unused legacy bridge has a named removal step. Do not carry more than one mixed semantic extraction per PR when it cannot be reviewed as a mechanical move.

### Gates for every substep

1. Record a post-T03 baseline from the same build/test variant, then compare discovery and execution. Use `go test -list '^(Test|Example|Fuzz)'` per package with the same race/tags, and `go test -json` results to check each run/pass/skip name (including table cases); normalize moved package paths via the mapping. Require equality for existing cases, with named additions for seam/architecture tests. Keep `TestMain`, build tags and fixture environment. `scripts/test-check-app-batches` verifies batch partition coverage. Run the normal `./scripts/check --split-app-race` SQLite and PostgreSQL CI lanes, Go build variants, and the affected tests called out below. Preserve T01's passing baseline. No claim of runtime parity follows from a bare count.
2. Require byte-identical `api/openapi.yaml`, `api/openapi/first-live.yaml`, `web/src/lib/schema.d.ts` and migration SQL, except for files explicitly moved with the same contents. Run `scripts/check-api`, `scripts/check-api-compatibility <base>`, regenerate Go bindings with `go generate ./internal/api/gen` after the path move, and run `scripts/check-migrations <base>` adapted to the mapped migration directories. Also compare ordered filename+blob hashes, fresh and upgraded SQLite/PostgreSQL schema descriptors, and both backends' populated upgrade/reopen tests. Generate ent in R2 and on each later schema edit; preserve ent structural output as above.
3. From fakes and a disposable local DB, capture and diff registered River kinds, queue/options/defaults, actual encoded args and retry/uniqueness for representative job actions, named schedules and their serialized definitions, health IDs, task keys, role/config-dependent registration, provider categories, settings keys, event catalog/templates/audience and Prometheus descriptors from both metrics registries. Compare outstanding and retried jobs across old/new binaries and confirm existing schedule rows get updated in place. Exclude timestamps and node/deadline values only with a documented comparer. Test both creation and replay with the existing HTTP fixtures. Keep migration snapshots, secrets-redaction checks and access tests intact. Use source literals and `go list` as corroboration rather than substituting them for runtime snapshots.

### R1. Guardrails and API seam

- **R1a, before package moves.** Add the graph test and exact triplet inventory. Snapshot registrations and persisted/runtime gates. Own graph and fixture/test changes only. Check all current edges plus negative fixtures and the test inventory. Roughly 4–8 files. Revert the guard/test commit together if needed.
- **R1b.** Add `platform/registry`, then bridge the existing workers, schedules, event catalogs, providers, health, metrics and housekeeping through one explicit module list. Split the registry core and registration manifest from wiring if the startup diff is over one review unit. Snapshot all registrations/options before moving each entry and cover duplicate/late registration and failure-before-start. Independent prep for metrics, checks/tasks and River adapters with one owner of `app.go/schedules.go`. Roughly 12–25 source/test files, primarily wiring; revert adapters and call sites together. _Merged:_ [#405](https://github.com/gpdl49/bonnyread/pull/405), [#406](https://github.com/gpdl49/bonnyread/pull/406).
- **R1c.** Decouple `internal/requestapi` from `App` (constructor, `staged_notifications.go`, result envelope) then move API directories and references in a mechanical commit. Separate access values first if doing so cuts reassignment of transport DTOs. Keep fresh generated bindings and route/coverage identity and replay tests. App façade and generated bindings have distinct owners; coordinator updates `cmd/bonnyread/api.go` and shared imports. Roughly 100 source/generated files plus call sites. Revert path rename and callers as a unit. Remove both requestapi→app exception entries. _Merged:_ [#408](https://github.com/gpdl49/bonnyread/pull/408), [#409](https://github.com/gpdl49/bonnyread/pull/409). The App-backed request HTTP tests moved from `requestapi` to `internal/app/request_http_*_test.go`; R5b moves them with the request code.

### R2. Flat platform packages and storage

- **R2a.** Move platform leaves (`dotnetregex`, `projectkeys`, `fixture`, `service`, `lan`, `localpeer`, `storage`, `telemetry`, `metrics/series`, `httpx`), then parallel preparation for `credentials`, `claim`, `jobkey`, `lease`, `node`, `schedule`, `ratelimit`, `health`, `notify`, `housekeeping` and `plugins`. Apply each package family and import rewrite serially where callers overlap. Keep TMDb sweep and host parser dependencies on the exact exception list until cut. Roughly two or three reviewable family PRs of 25–80 Go files each; use build tags and Windows compilation, host/guest ABI, and metrics/check/task manifests. Revert by family with its caller rewrite. _Merged:_ [#412](https://github.com/gpdl49/bonnyread/pull/412), [#413](https://github.com/gpdl49/bonnyread/pull/413), [#414](https://github.com/gpdl49/bonnyread/pull/414).
- **R2b.** First decouple schema value types, then single mechanical move of store, schema, generated ent, both migration directories and generation/config references. Separate semantic store repository moves into later R5–R8. Move generator input and output in one PR and normalize the generated diff to import/package/type qualifier changes; split prefixed schema renames into an adjacent mechanical commit if needed. Assign all schema edits to the generator owner. More than 1,000 generated Go files plus roughly 300 handwritten/migration/support files, so review the generator inputs separately from the generated artifact and require reproducibility. Revert generator source and generated outputs together, preserving migration versions and current data. Re-run backup restore, populated upgrades and PostgreSQL race/conformance. Remove generated/schema exceptions when moved type shapes no longer import upwards. _Merged:_ [#416](https://github.com/gpdl49/bonnyread/pull/416).

### R3. Shared domain moves and parser

- **R3a.** Move shared leaf/domain libraries using the package inventory (everything below `domain` except app extracts, plus `tvimportplan` in R8). Keep parser import changes in R3b. Move compiler/fixture entry points for Cardigann and IRC to their listed `cmd` packages. Order bottom-up from `go list`, with separately reviewable acquisition/provider, downloads, evaluation/PCD and catalogue/helper families. Dedicated owners prepare disjoint moves; coordinator applies shared import rewrites once per family. Expect 200+ files overall; use mechanical family PRs and focused provider/PCD/evaluation fixtures. Revert each family and its path rewrites. _Merged:_ [#418](https://github.com/gpdl49/bonnyread/pull/418), [#419](https://github.com/gpdl49/bonnyread/pull/419), [#420](https://github.com/gpdl49/bonnyread/pull/420), [#421](https://github.com/gpdl49/bonnyread/pull/421).
- **R3b.** Add parser types/Arr adapter, migrate pure call sites and fixtures, then engine-aware services and WASM host adapter. Move evaluator and parser trees last in the same set of PRs. Fixture/corpus work and host adapter can be prepared separately. Roughly 50 parser/evaluator files plus about 15 migrated consumer/test files. Preserve wired Arr engine, corpus agreements, fuzz/ABI and benchmark. Remove both plug-in→engine exceptions. Revert dependency injection and parser path moves in reverse order. Temporary direct parser call sites are removed by this substep's end. _Merged:_ [#422](https://github.com/gpdl49/bonnyread/pull/422), [#423](https://github.com/gpdl49/bonnyread/pull/423), [#424](https://github.com/gpdl49/bonnyread/pull/424).

### R4. Platform services extracted from app

- **R4a.** Nodes, integrity, change log, scheduler lifecycle and health (8 primary source moves/parts). Build before start with injected source callbacks. Readiness and PostgreSQL notification tests cover API/worker roles and shutdown. Node and change log prep can proceed separately from health/SSE; coordinator owns startup and `schedules.go`. _Merged:_ [#427](https://github.com/gpdl49/bonnyread/pull/427), [#428](https://github.com/gpdl49/bonnyread/pull/428), [#429](https://github.com/gpdl49/bonnyread/pull/429).
- **R4b.** Notify, plug-ins and outbound HTTP settings (6 primary files/parts), while separate work prepares backup and housekeeping (5 files/parts). Keep target CRUD wire adapters and per-area task hooks. Move TMDb sweep implementation/test to metadata in this substep so housekeeping imports only primitives. Move domain-dependent platform tests to their consuming area or app. Preserve plug-in trust/reload, webhook/event catalogs, backup validation and task snapshots. Revert each service/registration adapter as a unit. Also bring notification transport dispatch, templates, data schemas and the special test notification into registration, which R1b left in place. _Merged:_ [#430](https://github.com/gpdl49/bonnyread/pull/430), [#431](https://github.com/gpdl49/bonnyread/pull/431), [#432](https://github.com/gpdl49/bonnyread/pull/432).

### R5. Identity, then requests and issues

- **R5a.** Extract access values, audit transaction, then credentials/session/auth in slices (auth/admin, OIDC/forward/media server, bootstrap/native/TOTP). About 20 app files / 7.8k non-test lines; split into at least three PRs. Prepare auth provider code and policy conversion separately; audit seam and app façade have one owner. Keep local peer OS build tags and browser/device cases. Verify first Owner atomicity, scope, idempotency/audit, revocation semantics as built, permission cache and event visibility. _Merged:_ [#433](https://github.com/gpdl49/bonnyread/pull/433), [#436](https://github.com/gpdl49/bonnyread/pull/436), [#439](https://github.com/gpdl49/bonnyread/pull/439), [#440](https://github.com/gpdl49/bonnyread/pull/440).
- **R5b.** Move request repo and typed policy, then request lifecycle and issue HTTP bindings, then worker and projection (16 app files / 3.5k lines, plus store/request repo). Use application adapters for kind actions pending R8. Request quota/policy prep can run separately from issues, but approval/fulfil/worker and user request lifecycle merge through one coordinator. Verify replay/version errors, quota/slot authorization and atomic queue/fulfilment on both databases. Remove store→request once its repo moves. Revert by slice including façade and tests; existing request states remain readable. R8 removes the remaining movie and TV adapters in `internal/app/request_kind_actions.go`. _Merged:_ [#442](https://github.com/gpdl49/bonnyread/pull/442), [#443](https://github.com/gpdl49/bonnyread/pull/443), [#445](https://github.com/gpdl49/bonnyread/pull/445).

### R6. Acquisition, profiles/evaluation and metadata

- **R6a.** Acquisition CRUD+transports/caches/rate limits first, RSS/IRC/definitions next, and backlog/search dispatch last (19 files / 5.4k lines across 3 PRs). Keep kind-specific logic on ports backed by app until R8. Definition/IRC tests and transport prep can proceed separately. Shared `indexer_jobs.go`, DB schema and queue declarations have one integrator. Verify fixture search/RSS budgeting, proxy/client routing and Cardigann golden cases. Also bring managed indexer driver dispatch into registration, which R1b left in place. _Merged:_ [#451](https://github.com/gpdl49/bonnyread/pull/451), [#452](https://github.com/gpdl49/bonnyread/pull/452), [#453](https://github.com/gpdl49/bonnyread/pull/453).
- **R6b.** Prepare PCD repo/materialisation and evaluator seams in parallel, but land evaluator types first, then PCD repo, then profile/settings/preset integrations (17 files / 5.1k app lines, plus PCD repos across at least 3 PRs). Keep Dictionarry/custom-format agreement, conflict and rollback fixtures. Remove profile and evaluation edges out of store. R8 removes the remaining movie and TV adapters in `internal/app`. _Merged:_ [#460](https://github.com/gpdl49/bonnyread/pull/460), [#461](https://github.com/gpdl49/bonnyread/pull/461), [#463](https://github.com/gpdl49/bonnyread/pull/463).
- **R6c.** Move metadata client state/gates, refresh and mapping repositories (7 files / 1.4k app lines). Use port for TV projection pending R8. Compose metadata settings without reintroducing platform→domain imports. Re-run pinned metadata fixture refresh and health tests; remove store→XEM. Revert each extraction and registrations in reverse integration order. R8 moves the TV callbacks in `internal/app/metadata_kind_adapters.go`. _Merged:_ [#465](https://github.com/gpdl49/bonnyread/pull/465), [#466](https://github.com/gpdl49/bonnyread/pull/466), [#467](https://github.com/gpdl49/bonnyread/pull/467).

### R7. Downloads, importing, naming and library

- **R7a.** Download adapter construction and repo (including blackhole and platform variants), then workers/polling/cleanup and policies, then processing/target APIs and seeding (24 app files / 7.1k lines plus repo). Split into at least 3 PRs. Adapter and check fixture work can run separately from policy. Preserve action/failure handling, add receipts, orphan/retention, processing holds and replay tests including T01's `TestClientActionFinalFailure`. Revert each registration and runtime slice together. Also bring torrent client dispatch into registration, which R1b left in place. The phase and target row operations that both the store and downloads need are in `internal/platform/store/downloadrow`. R7b moves the import evidence and classification callbacks; R8 moves queue dispatch and the kind callbacks. _Merged:_ [#469](https://github.com/gpdl49/bonnyread/pull/469), [#470](https://github.com/gpdl49/bonnyread/pull/470), [#471](https://github.com/gpdl49/bonnyread/pull/471).
- **R7b.** Move library roots/adoption and common scan/probe primitives first, then import transfer/journal/recovery, then naming/render/rename and library scan orchestration (roughly 28 primary app files / 8k lines plus repos). Split into at least four PRs. Prep naming and importing behind already-defined root/probe interfaces; only the library integrator owns `rootfolder.go`, shared locking and scan façade. Keep movie/TV-specific scan/import operations behind app callbacks until R8. Verify import restart at each journal boundary, cross-node keys/fencing, rename/adoption fixtures, subtitle catalogue and rescan snapshots. Remove remaining store→domain edges and settings-preview→API edges. Revert each slice with its shared lock adapter and test wiring. R8a moves queue and attempt dispatch, R8b the movie callbacks and legacy movie projections, R8c the TV callbacks and the TV import recorder, and R8d the remaining adapters in `internal/app`. _Merged:_ [#476](https://github.com/gpdl49/bonnyread/pull/476), [#478](https://github.com/gpdl49/bonnyread/pull/478), [#479](https://github.com/gpdl49/bonnyread/pull/479), [#480](https://github.com/gpdl49/bonnyread/pull/480).

### R8. Movie and TV

- **R8a.** Extract shared `first_live` envelope, worker dispatcher and common attempt state ahead of either kind. Keep all current actions, health timeout and queue option dispatch. Composition injects existing actions, then switches each one at cutover. Own `commands.go/workflow.go/library_keys.go` together. Verify pre-existing serialized jobs in every queue dispatch to the same handler. _Merged:_ [#481](https://github.com/gpdl49/bonnyread/pull/481). The code is in `internal/domain/downloads/workflow`. R8b and R8c replace the movie and TV actions that `internal/app` still binds to it; R8d removes the remaining bindings.
- **R8b.** Movie catalogue/monitor, search/grab and download/import/scan/adoption/fulfil in two or three PRs (6 primary app files, about 1.6k lines plus split declarations and store repo). Verify first-live replay and imports against real integration fixtures. _Merged:_ [#484](https://github.com/gpdl49/bonnyread/pull/484), [#485](https://github.com/gpdl49/bonnyread/pull/485), [#488](https://github.com/gpdl49/bonnyread/pull/488). The code is in `internal/kinds/movie` and `internal/kinds/movie/catalog`; row reads that platform code needs are in `internal/platform/store/catalogrow`. R8d moves the remaining movie bindings in `internal/app`. The two tests that kill the process during a movie import run on SQLite only.
- **R8c.** TV catalogue/monitor/metadata, episode/season search and grabs, ordinary downloads+import, and pack workflows as at least four review units (34 primary files, about 8.4k lines plus repo and shared splits). Independent prep for catalog/metadata and pack worker files fits existing dependencies. Land in that order with one coordinator for shared workflow switch, API wiring, and kind ports. Verify standard/daily/search, TV visibility/follow/request scope, pack retry/lock/restart, and timestamps/keys across restart. _Merged:_ [#490](https://github.com/gpdl49/bonnyread/pull/490), [#492](https://github.com/gpdl49/bonnyread/pull/492), [#493](https://github.com/gpdl49/bonnyread/pull/493), [#494](https://github.com/gpdl49/bonnyread/pull/494). The code is in `internal/kinds/tv` and `internal/kinds/tv/catalog`. R8d moves the remaining TV bindings in `internal/app`.
- **R8d.** Explicit `movie.Module` and `tv.Module` bind actions, worker/schedule/check contributions and kind services. Remove all temporary app callbacks, old paths/aliases, and retired exception entries. Keep still-durable compatibility workers/keys. Add a structural test that API gets both kinds via interface and no kind imports another. The first phase-3 module will be included by explicit build-tag-specific composition files, and will ship an excluding build test. Revert kind slices with their app bindings in reverse order. Any rollback uses the matching pre-cutover binaries and the unchanged database/schema. Also add the transfer method that the monitored-movie API lacks.

## Risks and coordination

| Risk or open question | Recommendation |
|---|---|
| ARC-021 rule 4 literally excludes the existing command/app API composition and ARC-025 lacks kind-specific workflow registration. | Coordinator clarifies the root exceptions and exact interface-only kind direction. Use app wiring for invoking services, with Registrar collecting contributions; add typed action contribution for the existing multiplexed job through its shared workflow module, without a generic service locator. |
| PLT-023's untyped handler/default schedule model and PLT-024 startup order differ from the current runtime. | Amend PLT-023 for typed River binding, enrolment, dynamic reconciler, legacy typed settings and explicit provider instance updates. Update PLT-024 status with the actual as-built order. Move order changes to a separate behaviour task. |
| Store generation changes imply schema churn or cross-area repositories get imported by the platform. | Move storage shapes below the schema, validate old/new JSON round trips and descriptor hashes, keep migrations byte-identical as a prerequisite. Run populated upgrade and rolling tests against disposable data. |
| Existing tests depend on binding App fields, fake clocks and package globals. | Keep composition tests and port the fakes with the service seam. Preserve the TestMain probe override via injected test construction, including moved test suites where affected. |
| Shared root locks, download fences and after-commit hook timing could shift accidentally. | Retain one instance of each shared lock/registry and use existing transaction handle and hooks. Treat code that changes external side-effect order as a separate review. |
| Legacy queue work remains across deploy/revert, including retired schedules and action strings. | Preserve all persisted digests and run mixed-binary replay/rollback on both backends. Keep the retired worker and deletion of the retired schedule key. |
| Adult-removal, chart, parser attribution and later default-policy work overlap tooling/docs. | Pin R1 to the post-T01/T03 merge, keep D35/D36 coordination tests, and reconcile T02 spec text. Leave D38–D41 changes to their own delivery tasks. Make no licence, default, runtime provider or new-kind decisions here. |
| A future engine passes aggregate agreement but breaks a specific release, path or workflow. | Accept deviations only via explicit case evidence and review before switching. Do not set a new performance threshold as part of the mechanical move. |

After approval, the coordinator should link the Stage 2 rows to these substeps and gates, update ARC-021 rule 4 and PLT-023 as above, add path/status references for ARC-020–028 and D37/EVL parser, and keep PLT-024 as-built status and D34–D42 in sync with T02. Record implementation status when each corresponding step lands.

## Inventory verification

A throwaway verifier read the committed-tree inventory with ``git ls-files -z internal cmd``, parsed the package and file rows from this document, and compared multisets in both directions. It also required one declaration-level split row for every file marked split. A duplicate, omitted source or extra row failed the check. Go source directories under ``testdata`` are fixture entry points. They move to ``internal/platform/plugins/testdata/{guest,hostguest}`` and ``internal/platform/projectkeys/testdata/probe`` with the associated test, build and nested module paths.

```
app: 377 assigned (193 production, 184 test); missing=0 duplicate=0 extra=0
packages: 278 assigned; missing=0 duplicate=0 extra=0
splits: 50 marked; missing=0 duplicate=0 extra=0
```

Go list returned 1,503 package records including dependencies and synthetic test variants. The AST scan found 1,341 distinct repository import edges with test and production classes tracked separately. The 439 test/fuzz/benchmark entrypoint declarations under app include ``TestMain`` and OS-gated tests. This is a source inventory count. Execution counts come from the R1 baseline under each build target.

## Package inventory

Paths are repository-relative. Package rows cover tracked Go source directories, including the nested parser evaluation module. Move adjacent fixtures, embed inputs and build-tag variants with their source. Preserve package clauses unless the move joins an existing package.

| Source package | Target package |
|---|---|
| `cmd/bonnyread` | `cmd/bonnyread` |
| `cmd/fixture` | `cmd/fixture` |
| `internal/acquisition` | `internal/domain/acquisition` |
| `internal/acquisition/cardigann` | `internal/domain/acquisition/cardigann` |
| `internal/acquisition/cardigann/cmd/cardigannrecord` | `cmd/cardigannrecord` |
| `internal/acquisition/cardigann/cmd/v11inventory` | `cmd/v11inventory` |
| `internal/acquisition/cardigann/definitions` | `internal/domain/acquisition/cardigann/definitions` |
| `internal/acquisition/cardigann/engine` | `internal/domain/acquisition/cardigann/engine` |
| `internal/acquisition/cardigann/feed` | `internal/domain/acquisition/cardigann/feed` |
| `internal/acquisition/irc` | `internal/domain/acquisition/irc` |
| `internal/acquisition/irc/cmd/aliasids` | `cmd/aliasids` |
| `internal/acquisition/irc/ircfake` | `internal/domain/acquisition/irc/ircfake` |
| `internal/acquisition/native` | `internal/domain/acquisition/native` |
| `internal/acquisition/native/animebytes` | `internal/domain/acquisition/native/animebytes` |
| `internal/acquisition/native/avistaz` | `internal/domain/acquisition/native/avistaz` |
| `internal/acquisition/native/beyondhd` | `internal/domain/acquisition/native/beyondhd` |
| `internal/acquisition/native/btn` | `internal/domain/acquisition/native/btn` |
| `internal/acquisition/native/drivers` | `internal/domain/acquisition/native/drivers` |
| `internal/acquisition/native/filelist` | `internal/domain/acquisition/native/filelist` |
| `internal/acquisition/native/hdbits` | `internal/domain/acquisition/native/hdbits` |
| `internal/acquisition/native/ptp` | `internal/domain/acquisition/native/ptp` |
| `internal/acquisition/rssfeed` | `internal/domain/acquisition/rssfeed` |
| `internal/app` | `internal/app` |
| `internal/backlog` | `internal/domain/acquisition/backlog` |
| `internal/backup` | `internal/platform/backup` |
| `internal/claim` | `internal/platform/claim` |
| `internal/credentials` | `internal/platform/credentials` |
| `internal/dotnetregex` | `internal/platform/dotnetregex` |
| `internal/downloads/blackhole` | `internal/domain/downloads/blackhole` |
| `internal/downloads/client` | `internal/domain/downloads/client` |
| `internal/downloads/deluge` | `internal/domain/downloads/deluge` |
| `internal/downloads/deluge/delugetest` | `internal/domain/downloads/deluge/delugetest` |
| `internal/downloads/extract` | `internal/domain/downloads/extract` |
| `internal/downloads/housekeeping` | `internal/domain/downloads/housekeeping` |
| `internal/downloads/metainfo` | `internal/domain/downloads/metainfo` |
| `internal/downloads/pathmap` | `internal/domain/downloads/pathmap` |
| `internal/downloads/payload` | `internal/domain/downloads/payload` |
| `internal/downloads/policy` | `internal/domain/downloads/policy` |
| `internal/downloads/processing` | `internal/domain/downloads/processing` |
| `internal/downloads/qbittorrent` | `internal/domain/downloads/qbittorrent` |
| `internal/downloads/qbittorrent/qbtest` | `internal/domain/downloads/qbittorrent/qbtest` |
| `internal/downloads/rtorrent` | `internal/domain/downloads/rtorrent` |
| `internal/downloads/rtorrent/rtorrenttest` | `internal/domain/downloads/rtorrent/rtorrenttest` |
| `internal/downloads/seeding` | `internal/domain/downloads/seeding` |
| `internal/downloads/tracker` | `internal/domain/downloads/tracker` |
| `internal/downloads/transmission` | `internal/domain/downloads/transmission` |
| `internal/downloads/transmission/transmissiontest` | `internal/domain/downloads/transmission/transmissiontest` |
| `internal/evaluation/cftest` | `internal/domain/evaluation/cftest` |
| `internal/evaluation/cond` | `internal/domain/evaluation/cond` |
| `internal/evaluation/customformat` | `internal/domain/evaluation/customformat` |
| `internal/evaluation/evaluate` | `internal/domain/evaluation/evaluate` |
| `internal/evaluation/facts` | `internal/domain/evaluation/facts` |
| `internal/evaluation/quality` | `internal/domain/evaluation/quality` |
| `internal/evaluation/rank` | `internal/domain/evaluation/rank` |
| `internal/evaluation/simulate` | `internal/domain/evaluation/simulate` |
| `internal/fileclass` | `internal/domain/importing/fileclass` |
| `internal/fixture` | `internal/platform/fixture` |
| `internal/health` | `internal/platform/health` |
| `internal/housekeeping` | `internal/platform/housekeeping` |
| `internal/httpapi` | `internal/api` |
| `internal/httpapi/gen` | `internal/api/gen` |
| `internal/httpx` | `internal/platform/httpx` |
| `internal/httpx/settings` | `internal/platform/httpx/settings` |
| `internal/identity/breached` | `internal/domain/identity/breached` |
| `internal/identity/breached/gen` | `internal/domain/identity/breached/gen` |
| `internal/identity/mediaserver` | `internal/domain/identity/mediaserver` |
| `internal/identity/mediaserver/mediaservertest` | `internal/domain/identity/mediaserver/mediaservertest` |
| `internal/identity/oidc` | `internal/domain/identity/oidc` |
| `internal/identity/oidc/oidctest` | `internal/domain/identity/oidc/oidctest` |
| `internal/importpipeline` | `internal/domain/importing/pipeline` |
| `internal/jobkey` | `internal/platform/jobkey` |
| `internal/lan` | `internal/platform/lan` |
| `internal/lease` | `internal/platform/lease` |
| `internal/library` | `internal/domain/library` |
| `internal/libraryadoption` | `internal/domain/library/adoption` |
| `internal/libraryscan` | `internal/domain/library/scan` |
| `internal/localpeer` | `internal/platform/localpeer` |
| `internal/metadata` | `internal/domain/metadata` |
| `internal/metadata/cooldown` | `internal/domain/metadata/cooldown` |
| `internal/metadata/mappings` | `internal/domain/metadata/mappings` |
| `internal/metadata/refresh` | `internal/domain/metadata/refresh` |
| `internal/metadata/tmdb` | `internal/domain/metadata/tmdb` |
| `internal/metadata/tvassemble` | `internal/domain/metadata/tvassemble` |
| `internal/metadata/tvdb` | `internal/domain/metadata/tvdb` |
| `internal/metadata/tvresolve` | `internal/domain/metadata/tvresolve` |
| `internal/metadata/xem` | `internal/domain/metadata/xem` |
| `internal/metadatawriter` | `internal/domain/importing/metadatawriter` |
| `internal/metrics` | `internal/platform/metrics` |
| `internal/metrics/series` | `internal/platform/metrics/series` |
| `internal/metrics/series/seriestest` | `internal/platform/metrics/series/seriestest` |
| `internal/naming` | `internal/domain/naming` |
| `internal/node` | `internal/platform/node` |
| `internal/notify` | `internal/platform/notify` |
| `internal/notify/contract` | `internal/platform/notify/contract` |
| `internal/nzbfast` | `internal/domain/downloads/nzbfast` |
| `internal/pcd` | `internal/domain/profiles/pcd` |
| `internal/pcd/bundled` | `internal/domain/profiles/pcd/bundled` |
| `internal/pcd/pcdtest` | `internal/domain/profiles/pcd/pcdtest` |
| `internal/placement` | `internal/domain/importing/placement` |
| `internal/plugins` | `internal/platform/plugins` |
| `internal/plugins/approval` | `internal/platform/plugins/approval` |
| `internal/plugins/bundle` | `internal/platform/plugins/bundle` |
| `internal/plugins/conformance` | `internal/platform/plugins/conformance` |
| `internal/plugins/manager` | `internal/platform/plugins/manager` |
| `internal/plugins/plugintest` | `internal/platform/plugins/plugintest` |
| `internal/plugins/registry` | `internal/platform/plugins/registry` |
| `internal/plugins/trust` | `internal/platform/plugins/trust` |
| `internal/profiles/merge` | `internal/domain/profiles/merge` |
| `internal/profiles/pcdcodec` | `internal/domain/profiles/pcdcodec` |
| `internal/profiles/validate` | `internal/domain/profiles/validate` |
| `internal/projectkeys` | `internal/platform/projectkeys` |
| `internal/ratelimit` | `internal/platform/ratelimit` |
| `internal/recycle` | `internal/domain/importing/recycle` |
| `internal/releaseparser` | `internal/domain/releaseparser` |
| `internal/releaseparser/eval` | `internal/domain/releaseparser/eval` |
| `internal/releaseparser/movie` | `internal/domain/releaseparser/arr/movie` |
| `internal/releaseparser/tv` | `internal/domain/releaseparser/arr/tv` |
| `internal/request` | `internal/domain/request` |
| `internal/requestapi` | `internal/api/requestadapter` |
| `internal/schedule` | `internal/platform/schedule` |
| `internal/service` | `internal/platform/service` |
| `internal/settingspreview` | `internal/domain/settingspreview` |
| `internal/storage` | `internal/platform/storage` |
| `internal/store` | `internal/platform/store` |
| `internal/store/ent` | `internal/platform/store/ent` |
| `internal/store/ent/alttitle` | `internal/platform/store/ent/alttitle` |
| `internal/store/ent/animeidmap` | `internal/platform/store/ent/animeidmap` |
| `internal/store/ent/apikey` | `internal/platform/store/ent/apikey` |
| `internal/store/ent/auditevent` | `internal/platform/store/ent/auditevent` |
| `internal/store/ent/backlogrule` | `internal/platform/store/ent/backlogrule` |
| `internal/store/ent/backupsettings` | `internal/platform/store/ent/backupsettings` |
| `internal/store/ent/blackholestate` | `internal/platform/store/ent/blackholestate` |
| `internal/store/ent/blocklist` | `internal/platform/store/ent/blocklist` |
| `internal/store/ent/blocklistexpiry` | `internal/platform/store/ent/blocklistexpiry` |
| `internal/store/ent/catalogextrafile` | `internal/platform/store/ent/catalogextrafile` |
| `internal/store/ent/catalogfile` | `internal/platform/store/ent/catalogfile` |
| `internal/store/ent/catalogfileextra` | `internal/platform/store/ent/catalogfileextra` |
| `internal/store/ent/catalogfilelink` | `internal/platform/store/ent/catalogfilelink` |
| `internal/store/ent/concurrencyslot` | `internal/platform/store/ent/concurrencyslot` |
| `internal/store/ent/credential` | `internal/platform/store/ent/credential` |
| `internal/store/ent/customformat` | `internal/platform/store/ent/customformat` |
| `internal/store/ent/customformatcondition` | `internal/platform/store/ent/customformatcondition` |
| `internal/store/ent/definition` | `internal/platform/store/ent/definition` |
| `internal/store/ent/definitionfeed` | `internal/platform/store/ent/definitionfeed` |
| `internal/store/ent/definitionset` | `internal/platform/store/ent/definitionset` |
| `internal/store/ent/delayprofile` | `internal/platform/store/ent/delayprofile` |
| `internal/store/ent/delayslot` | `internal/platform/store/ent/delayslot` |
| `internal/store/ent/devicecredential` | `internal/platform/store/ent/devicecredential` |
| `internal/store/ent/download` | `internal/platform/store/ent/download` |
| `internal/store/ent/downloadevent` | `internal/platform/store/ent/downloadevent` |
| `internal/store/ent/downloadfile` | `internal/platform/store/ent/downloadfile` |
| `internal/store/ent/downloadpathmapping` | `internal/platform/store/ent/downloadpathmapping` |
| `internal/store/ent/downloadpolicy` | `internal/platform/store/ent/downloadpolicy` |
| `internal/store/ent/downloadpolicysettings` | `internal/platform/store/ent/downloadpolicysettings` |
| `internal/store/ent/downloadtarget` | `internal/platform/store/ent/downloadtarget` |
| `internal/store/ent/edition` | `internal/platform/store/ent/edition` |
| `internal/store/ent/egressproxy` | `internal/platform/store/ent/egressproxy` |
| `internal/store/ent/entity` | `internal/platform/store/ent/entity` |
| `internal/store/ent/enttest` | `internal/platform/store/ent/enttest` |
| `internal/store/ent/episodeinfo` | `internal/platform/store/ent/episodeinfo` |
| `internal/store/ent/evaluationsettings` | `internal/platform/store/ent/evaluationsettings` |
| `internal/store/ent/event` | `internal/platform/store/ent/event` |
| `internal/store/ent/exclusion` | `internal/platform/store/ent/exclusion` |
| `internal/store/ent/externalid` | `internal/platform/store/ent/externalid` |
| `internal/store/ent/filecontentpolicy` | `internal/platform/store/ent/filecontentpolicy` |
| `internal/store/ent/follow` | `internal/platform/store/ent/follow` |
| `internal/store/ent/forwardauthsettings` | `internal/platform/store/ent/forwardauthsettings` |
| `internal/store/ent/grabdecision` | `internal/platform/store/ent/grabdecision` |
| `internal/store/ent/grabslot` | `internal/platform/store/ent/grabslot` |
| `internal/store/ent/groupmappingrule` | `internal/platform/store/ent/groupmappingrule` |
| `internal/store/ent/healthissue` | `internal/platform/store/ent/healthissue` |
| `internal/store/ent/hook` | `internal/platform/store/ent/hook` |
| `internal/store/ent/identity` | `internal/platform/store/ent/identity` |
| `internal/store/ent/identitysettings` | `internal/platform/store/ent/identitysettings` |
| `internal/store/ent/importlist` | `internal/platform/store/ent/importlist` |
| `internal/store/ent/importreasonpolicy` | `internal/platform/store/ent/importreasonpolicy` |
| `internal/store/ent/indexer` | `internal/platform/store/ent/indexer` |
| `internal/store/ent/indexerdiscoveredrelease` | `internal/platform/store/ent/indexerdiscoveredrelease` |
| `internal/store/ent/indexersearch` | `internal/platform/store/ent/indexersearch` |
| `internal/store/ent/indexersession` | `internal/platform/store/ent/indexersession` |
| `internal/store/ent/indexerstate` | `internal/platform/store/ent/indexerstate` |
| `internal/store/ent/intent` | `internal/platform/store/ent/intent` |
| `internal/store/ent/intentscope` | `internal/platform/store/ent/intentscope` |
| `internal/store/ent/ircchannel` | `internal/platform/store/ent/ircchannel` |
| `internal/store/ent/ircnetwork` | `internal/platform/store/ent/ircnetwork` |
| `internal/store/ent/issue` | `internal/platform/store/ent/issue` |
| `internal/store/ent/issuecomment` | `internal/platform/store/ent/issuecomment` |
| `internal/store/ent/item` | `internal/platform/store/ent/item` |
| `internal/store/ent/itemslot` | `internal/platform/store/ent/itemslot` |
| `internal/store/ent/lease` | `internal/platform/store/ent/lease` |
| `internal/store/ent/leasemember` | `internal/platform/store/ent/leasemember` |
| `internal/store/ent/librarygroup` | `internal/platform/store/ent/librarygroup` |
| `internal/store/ent/librarygroupmember` | `internal/platform/store/ent/librarygroupmember` |
| `internal/store/ent/libraryscan` | `internal/platform/store/ent/libraryscan` |
| `internal/store/ent/localosidentity` | `internal/platform/store/ent/localosidentity` |
| `internal/store/ent/loginchallenge` | `internal/platform/store/ent/loginchallenge` |
| `internal/store/ent/loginthrottle` | `internal/platform/store/ent/loginthrottle` |
| `internal/store/ent/mappingdataset` | `internal/platform/store/ent/mappingdataset` |
| `internal/store/ent/mediaserver` | `internal/platform/store/ent/mediaserver` |
| `internal/store/ent/mediasettings` | `internal/platform/store/ent/mediasettings` |
| `internal/store/ent/mediasettingspreset` | `internal/platform/store/ent/mediasettingspreset` |
| `internal/store/ent/metadatadoc` | `internal/platform/store/ent/metadatadoc` |
| `internal/store/ent/metadatarefresh` | `internal/platform/store/ent/metadatarefresh` |
| `internal/store/ent/metadatasourcestate` | `internal/platform/store/ent/metadatasourcestate` |
| `internal/store/ent/metadatawritersettings` | `internal/platform/store/ent/metadatawritersettings` |
| `internal/store/ent/migrate` | `internal/platform/store/ent/migrate` |
| `internal/store/ent/namingpreset` | `internal/platform/store/ent/namingpreset` |
| `internal/store/ent/namingscheme` | `internal/platform/store/ent/namingscheme` |
| `internal/store/ent/node` | `internal/platform/store/ent/node` |
| `internal/store/ent/notificationdelivery` | `internal/platform/store/ent/notificationdelivery` |
| `internal/store/ent/notificationjobfailure` | `internal/platform/store/ent/notificationjobfailure` |
| `internal/store/ent/notificationsubscription` | `internal/platform/store/ent/notificationsubscription` |
| `internal/store/ent/notificationtarget` | `internal/platform/store/ent/notificationtarget` |
| `internal/store/ent/oidcprovider` | `internal/platform/store/ent/oidcprovider` |
| `internal/store/ent/operation` | `internal/platform/store/ent/operation` |
| `internal/store/ent/pairingsecret` | `internal/platform/store/ent/pairingsecret` |
| `internal/store/ent/pcdblob` | `internal/platform/store/ent/pcdblob` |
| `internal/store/ent/pcddatabase` | `internal/platform/store/ent/pcddatabase` |
| `internal/store/ent/pcdentity` | `internal/platform/store/ent/pcdentity` |
| `internal/store/ent/pcdevent` | `internal/platform/store/ent/pcdevent` |
| `internal/store/ent/pcdpatch` | `internal/platform/store/ent/pcdpatch` |
| `internal/store/ent/pcdpull` | `internal/platform/store/ent/pcdpull` |
| `internal/store/ent/pcdtreefile` | `internal/platform/store/ent/pcdtreefile` |
| `internal/store/ent/pendinggrab` | `internal/platform/store/ent/pendinggrab` |
| `internal/store/ent/plugin` | `internal/platform/store/ent/plugin` |
| `internal/store/ent/pluginkv` | `internal/platform/store/ent/pluginkv` |
| `internal/store/ent/plugintrustkey` | `internal/platform/store/ent/plugintrustkey` |
| `internal/store/ent/predicate` | `internal/platform/store/ent/predicate` |
| `internal/store/ent/proberesult` | `internal/platform/store/ent/proberesult` |
| `internal/store/ent/processingrule` | `internal/platform/store/ent/processingrule` |
| `internal/store/ent/profilescore` | `internal/platform/store/ent/profilescore` |
| `internal/store/ent/qualityprofile` | `internal/platform/store/ent/qualityprofile` |
| `internal/store/ent/qualitysize` | `internal/platform/store/ent/qualitysize` |
| `internal/store/ent/qualitysizepreset` | `internal/platform/store/ent/qualitysizepreset` |
| `internal/store/ent/ratelimitkey` | `internal/platform/store/ent/ratelimitkey` |
| `internal/store/ent/ratelimitusage` | `internal/platform/store/ent/ratelimitusage` |
| `internal/store/ent/recyclebinsettings` | `internal/platform/store/ent/recyclebinsettings` |
| `internal/store/ent/recycleentry` | `internal/platform/store/ent/recycleentry` |
| `internal/store/ent/releasedecision` | `internal/platform/store/ent/releasedecision` |
| `internal/store/ent/requestquota` | `internal/platform/store/ent/requestquota` |
| `internal/store/ent/roleassignment` | `internal/platform/store/ent/roleassignment` |
| `internal/store/ent/rootfolder` | `internal/platform/store/ent/rootfolder` |
| `internal/store/ent/rootfolderbootstrap` | `internal/platform/store/ent/rootfolderbootstrap` |
| `internal/store/ent/runtime` | `internal/platform/store/ent/runtime` |
| `internal/store/ent/scenemapping` | `internal/platform/store/ent/scenemapping` |
| `internal/store/ent/schedule` | `internal/platform/store/ent/schedule` |
| `internal/store/ent/schema` | `internal/platform/store/schema` |
| `internal/store/ent/search` | `internal/platform/store/ent/search` |
| `internal/store/ent/searchintent` | `internal/platform/store/ent/searchintent` |
| `internal/store/ent/searchledger` | `internal/platform/store/ent/searchledger` |
| `internal/store/ent/seedingrule` | `internal/platform/store/ent/seedingrule` |
| `internal/store/ent/seriesinfo` | `internal/platform/store/ent/seriesinfo` |
| `internal/store/ent/server` | `internal/platform/store/ent/server` |
| `internal/store/ent/session` | `internal/platform/store/ent/session` |
| `internal/store/ent/slotdefinition` | `internal/platform/store/ent/slotdefinition` |
| `internal/store/ent/slotprofile` | `internal/platform/store/ent/slotprofile` |
| `internal/store/ent/solver` | `internal/platform/store/ent/solver` |
| `internal/store/ent/solverclearance` | `internal/platform/store/ent/solverclearance` |
| `internal/store/ent/subject` | `internal/platform/store/ent/subject` |
| `internal/store/ent/subtitle` | `internal/platform/store/ent/subtitle` |
| `internal/store/ent/title` | `internal/platform/store/ent/title` |
| `internal/store/ent/titleslot` | `internal/platform/store/ent/titleslot` |
| `internal/store/ent/torrentclient` | `internal/platform/store/ent/torrentclient` |
| `internal/store/ent/totprecoverycode` | `internal/platform/store/ent/totprecoverycode` |
| `internal/store/ent/totpsecret` | `internal/platform/store/ent/totpsecret` |
| `internal/store/ent/track` | `internal/platform/store/ent/track` |
| `internal/store/ent/tvpackdownload` | `internal/platform/store/ent/tvpackdownload` |
| `internal/store/ent/tvpackplacement` | `internal/platform/store/ent/tvpackplacement` |
| `internal/store/ent/tvsearch` | `internal/platform/store/ent/tvsearch` |
| `internal/store/ent/unmappedfile` | `internal/platform/store/ent/unmappedfile` |
| `internal/store/ent/user` | `internal/platform/store/ent/user` |
| `internal/store/ent/watchernode` | `internal/platform/store/ent/watchernode` |
| `internal/store/migrationgen` | `internal/platform/store/migrationgen` |
| `internal/store/model` | `internal/platform/store/model` |
| `internal/store/storetest` | `internal/platform/store/storetest` |
| `internal/telemetry` | `internal/platform/telemetry` |
| `internal/tvimportplan` | `internal/kinds/tv/importplan` |
| `internal/wanted` | `internal/domain/library/wanted` |

## App file inventory

Source paths are relative to `internal/app/`. A split row has one primary destination and a declaration-level rule in the split table. Whole assignments use the common API adapter rule.

State lists direct App field selections visible in the file, including selections through worker and attempt receivers. Calls lists up to four cross-owner App methods found by AST inspection. Constructors, literals, function values and aliases require the additional review described above. Integration tests stay with the composition root to exercise the wired application.

### `internal/api` (R1/R8)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `commands.go` | split | `server`, `store` | `addTVSeries`, `authorizeTVPackGrabJob`, `clock`, `confirmLibraryAdoption` |
| `staged_notifications.go` | whole | – | – |

### `internal/app` (R1–R8)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `app.go` | split | `adoption`, `blackholeOwner`, `downloadDir`, `draining`, `files`, `housekeeping`, `nodeID`, `notifications`, `profileDefaults`, `rootMu`, `started`, `stateDir`, `store` | `addBacklogWorkers`, `addDefinitionWorkers`, `addIRC`, `addIdentityWorkers` |
| `auth_bootstrap_test.go` | whole | – | – |
| `auth_forward_test.go` | whole | – | – |
| `auth_identity_test.go` | whole | – | – |
| `auth_logout_test.go` | whole | – | – |
| `auth_media_server_test.go` | whole | – | – |
| `auth_native_test.go` | whole | – | – |
| `auth_oidc_logout_test.go` | whole | – | – |
| `auth_oidc_test.go` | whole | – | – |
| `auth_pairing_test.go` | whole | – | – |
| `auth_password_test.go` | whole | – | – |
| `auth_release_test.go` | whole | – | – |
| `auth_scopes_test.go` | whole | – | – |
| `auth_users_test.go` | whole | – | – |
| `autograb_test.go` | whole | `store` | `Authenticate`, `ListGrabDecisions`, `Login`, `autograb` |
| `backlog_rules_test.go` | whole | – | – |
| `backup_schema_test.go` | whole | – | – |
| `backup_test.go` | whole | – | – |
| `blocklist_expiry_test.go` | whole | – | – |
| `cardigann_indexer_test.go` | whole | `store` | `CreateIndexer`, `TestIndexer`, `UpdateDefinitionFeedPin`, `fetchIndexerPayload` |
| `cardigann_session_test.go` | whole | `store` | `CreateIndexer`, `DeleteIndexer`, `GetIndexer`, `GetIndexerCaptcha` |
| `catalog_subtitles_test.go` | whole | `scans`, `store` | `CreateRootFolder`, `runScan` |
| `changelog_test.go` | whole | – | – |
| `decision_test.go` | whole | `store` | – |
| `definition_feeds_test.go` | whole | `store` | `ListDefinitionFeeds`, `RefreshDefinitionFeed`, `UpdateDefinitionFeedPin` |
| `definition_health_test.go` | whole | `store` | `CreateIndexer`, `GetIndexer`, `ListDefinitionFeeds`, `RefreshDefinitionFeed` |
| `delay_test.go` | whole | – | – |
| `download_actions_test.go` | whole | `keepCompleted`, `keepFailed`, `store` | `Execute` |
| `download_client_actions_test.go` | whole | `clientSnapshots`, `store` | `pollDownloadClient`, `recordClientActionFailed` |
| `download_housekeeping_test.go` | whole | `downloadDir`, `downloader` | `cleanDownloadOrphans`, `torrentClient` |
| `download_policy_settings_test.go` | whole | `store` | `GetDownloadPolicies`, `GetFileContentPolicies`, `ReplaceDownloadPolicies`, `ReplaceFileContentPolicies` |
| `download_policy_test.go` | whole | `downloadDir`, `store` | `ReplaceDownloadPolicies` |
| `download_staging_test.go` | whole | `downloadDir`, `store` | `CreateIndexer`, `GetProcessingRules`, `ReplaceProcessingRules`, `ReplaceTorrentClient` |
| `download_target_helpers_test.go` | whole | – | – |
| `download_targets_test.go` | whole | – | – |
| `filesystem.go` | whole | – | – |
| `filesystem_test.go` | whole | – | – |
| `freespace_test.go` | whole | – | – |
| `health_test.go` | whole | – | – |
| `import_lists_api_test.go` | whole | `store` | `CreateExclusion`, `CreateImportList`, `DecideImportListIntent`, `DeleteExclusion` |
| `import_lists_test.go` | whole | `store` | `SyncImportLists` |
| `import_reason_policy_test.go` | whole | `store` | `GetImportReasonPolicies`, `ReplaceImportReasonPolicies` |
| `import_restart_test.go` | whole | `files`, `store` | `CreateNamingScheme`, `SetNamingAssignment`, `enqueue` |
| `import_sample_test.go` | whole | `scans`, `store` | `probeSource`, `probeWaitingImports` |
| `import_targets_test.go` | whole | `store` | – |
| `import_transfer_test.go` | whole | `files` | – |
| `import_upgrade_test.go` | whole | `store` | `enqueue` |
| `indexer_rate_test.go` | whole | `store` | `CreateIndexer`, `DeleteIndexer`, `IndexerBudget`, `SetIndexerIRCHealth` |
| `indexers_test.go` | whole | `queryMemo`, `store` | `Authenticate`, `CreateIndexer`, `Execute`, `ListReleaseDecisions` |
| `irc_test.go` | whole | `irc`, `store` | `CreateIndexer`, `CreateIrcNetwork`, `DeleteIndexer`, `DeleteIrcNetwork` |
| `lan_access_test.go` | whole | – | – |
| `library_adoption_fixture_test.go` | whole | – | – |
| `library_adoption_test.go` | whole | – | – |
| `library_keys_test.go` | whole | `store` | – |
| `local_pairing_unix_test.go` | whole | – | – |
| `main_test.go` | whole | – | – |
| `mapping_datasets_test.go` | whole | `store` | `CreateSceneMapping`, `DeleteSceneMapping`, `ListAnimeIDs`, `ListMappingDatasets` |
| `media_settings_test.go` | whole | – | – |
| `metadata_attribution_test.go` | whole | – | – |
| `metadata_credentials_test.go` | whole | – | – |
| `metadata_refresh_test.go` | whole | – | – |
| `metadata_sources_test.go` | whole | – | – |
| `metadata_terms_test.go` | whole | – | – |
| `metadata_tmdb_test.go` | whole | – | – |
| `metadata_writers_test.go` | whole | `downloader`, `store` | `GetMetadataWriterSettings`, `ReplaceMetadataWriterSettings`, `enqueue`, `runScan` |
| `movie_catalog_test.go` | whole | – | – |
| `movie_metadata_search_test.go` | whole | – | – |
| `movie_metadata_test.go` | whole | – | – |
| `multiprocess_conformance_test.go` | whole | – | – |
| `naming_adoption_test.go` | whole | – | – |
| `naming_import_test.go` | whole | `downloader`, `files`, `store` | `CreateRootFolder`, `ReplaceImportReasonPolicies`, `enqueue` |
| `naming_rename_apply_test.go` | whole | `store` | `ApplyRenamePlan`, `GetRenamePlan` |
| `naming_rename_plan_test.go` | whole | – | – |
| `naming_settings_test.go` | whole | – | – |
| `naming_test.go` | whole | – | – |
| `naming_workflow_test.go` | whole | – | – |
| `native_indexer_test.go` | whole | `store` | `CreateIndexer`, `ListNativeIndexerDrivers`, `TestIndexer`, `fetchIndexerPayload` |
| `node_id_test.go` | whole | – | – |
| `nodes_test.go` | whole | – | – |
| `notification_authorization_test.go` | whole | – | – |
| `notification_email_test.go` | whole | – | – |
| `notification_message_test.go` | whole | – | – |
| `open_test.go` | whole | – | – |
| `path_mappings_test.go` | whole | `downloadDir`, `store` | `GetDownloadPathMappings`, `ReplaceDownloadPathMappings` |
| `platform_coordination_test.go` | whole | – | – |
| `platform_health_test.go` | whole | – | – |
| `plugins_api_test.go` | whole | – | – |
| `postgres_conformance_test.go` | whole | – | – |
| `probe_cache_test.go` | whole | – | – |
| `probe_facts_test.go` | whole | – | – |
| `profile_announce_conditions_test.go` | whole | – | – |
| `profile_databases_test.go` | whole | – | – |
| `profile_defaults_test.go` | whole | – | – |
| `profile_delay_extension_test.go` | whole | – | – |
| `profile_entities_test.go` | whole | – | – |
| `profile_extension_add_test.go` | whole | – | – |
| `profile_extension_test.go` | whole | – | – |
| `profile_listings_test.go` | whole | – | – |
| `profile_materialise_test.go` | whole | – | – |
| `profile_notifications_test.go` | whole | – | – |
| `profile_preset_apply_test.go` | whole | – | – |
| `profile_presets_test.go` | whole | – | – |
| `profile_preview_test.go` | whole | – | – |
| `profile_publish_test.go` | whole | – | – |
| `profile_regex_test_test.go` | whole | – | – |
| `profile_test.go` | whole | – | – |
| `profile_tests_test.go` | whole | – | – |
| `profile_tokens_test.go` | whole | – | – |
| `profile_tv_test.go` | whole | – | – |
| `profile_unlink_test.go` | whole | – | – |
| `recycle_bin_test.go` | whole | `downloadDir`, `store` | `GetRecycleBinSettings`, `ReplaceRecycleBinSettings`, `purgeRecycleBins` |
| `request_access_test.go` | whole | – | – |
| `rootfolder_migration_test.go` | whole | `store` | `GetNamingAssignment`, `ListRootFolders` |
| `rootfolder_test.go` | whole | – | – |
| `rss_indexer_test.go` | whole | `store` | `CreateIndexer`, `TestIndexer`, `fetchIndexerPayload`, `indexerCaps` |
| `scan_followups_test.go` | whole | `downloader`, `store` | `promoteFallback` |
| `scan_postgres_test.go` | whole | `scans`, `store` | `startScans`, `stopScans` |
| `scan_test.go` | whole | – | – |
| `scan_tv_test.go` | whole | `store` | – |
| `search_queue_lanes_test.go` | whole | – | – |
| `seeding_rules_test.go` | whole | `store` | `GetSeedingRules`, `ReplaceSeedingRules` |
| `service_account_cli_test.go` | whole | – | – |
| `settings_preview_test.go` | whole | – | `Execute`, `setupSettingsPreview` |
| `sqlite_conformance_test.go` | whole | `store` | `enqueue` |
| `torrent_blackhole_test.go` | whole | `blackholeOwner`, `downloadDir`, `store` | `CreateIndexer`, `GetTorrentClient`, `ReplaceTorrentClient`, `TestTorrentClient` |
| `torrent_clients_test.go` | whole | `downloadDir`, `store` | `DeleteTorrentClient`, `ListUnmanagedDownloadItems`, `Login`, `ReplaceTorrentClient` |
| `torrent_deluge_caps_test.go` | whole | – | – |
| `torrent_payload_test.go` | whole | – | – |
| `torrent_rtorrent_caps_test.go` | whole | – | – |
| `torrent_seeding_test.go` | whole | `downloadDir`, `store` | `GetTorrentClient`, `ReplaceTorrentClient`, `recordClientAbsences`, `requestRedownload` |
| `torrent_test.go` | whole | `downloadDir`, `store` | `Login`, `ReplaceTorrentClient` |
| `torrent_transmission_test.go` | whole | `downloadDir`, `store` | `Login`, `ReplaceTorrentClient` |
| `torrent_unregistered_test.go` | whole | – | – |
| `totp_test.go` | whole | – | – |
| `transmission_daemon_test.go` | whole | `downloadDir`, `store` | `CreateIndexer`, `ReplaceTorrentClient` |
| `tv_autograb_dispatch_test.go` | whole | `budgetOverride`, `downloadDir`, `store` | `CreateIndexer`, `autograbTVEpisode`, `dispatchSearchQueue`, `queueItemSearch` |
| `tv_autograb_test.go` | whole | `store` | `CreateDelayProfile`, `CreateIndexer`, `ReplaceTVDelaySlot`, `autograbTV` |
| `tv_catalog_test.go` | whole | – | – |
| `tv_daily_test.go` | whole | – | – |
| `tv_download_staging_test.go` | whole | `downloadDir`, `store` | `ReplaceProcessingRules`, `ResolveDownloadProcessing` |
| `tv_download_worker_test.go` | whole | `downloadDir`, `downloader`, `files`, `notifications`, `store` | `CreateIndexer`, `addIndexerWorkers`, `enqueue`, `reserveIndexerRequest` |
| `tv_downloads_test.go` | whole | `store` | – |
| `tv_grab_test.go` | whole | `server`, `store` | `Authenticate`, `CreateIndexer`, `Execute`, `notificationAudience` |
| `tv_health_test.go` | whole | – | – |
| `tv_import_lock_test.go` | whole | `files`, `store` | `CreateRootFolder`, `DeleteRootFolder`, `ListRootFolders`, `ReplaceRootFolder` |
| `tv_import_plan_test.go` | whole | `downloadDir`, `files`, `store` | `CreateNamingScheme`, `DeleteNamingScheme`, `GetNamingAssignment`, `ListNamingSchemes` |
| `tv_import_recovery_test.go` | whole | `downloadDir`, `files`, `store` | – |
| `tv_import_restart_test.go` | whole | `store` | – |
| `tv_import_retry_test.go` | whole | `server`, `store` | – |
| `tv_import_worker_test.go` | whole | `downloadDir`, `files`, `keepCompleted`, `scans`, `store` | `ReplaceImportReasonPolicies` |
| `tv_library_import_test.go` | whole | `store` | – |
| `tv_monitoring_test.go` | whole | – | – |
| `tv_notification_events_test.go` | whole | `store` | – |
| `tv_pack_autograb_test.go` | whole | `store` | `CreateIndexer`, `autograbTVEpisode`, `setTVEpisodeMonitoring` |
| `tv_pack_grab_test.go` | whole | `store` | `Authenticate`, `prepareTVPackGrab` |
| `tv_pack_import_lock_test.go` | whole | `files`, `store` | – |
| `tv_pack_import_worker_test.go` | whole | `downloadDir`, `downloader`, `files`, `store` | `enqueueTVPackImport`, `enqueueTVPackSubmission`, `getJob` |
| `tv_pack_retry_test.go` | whole | `store` | – |
| `tv_pack_status_test.go` | whole | `store` | – |
| `tv_pack_worker_test.go` | whole | `store` | `clock`, `enqueueTVPackImport`, `enqueueTVPackSubmission`, `getJob` |
| `tv_request_slot_test.go` | whole | `store` | `ensureTVRequestSlot`, `setupTVMonitoringRoot` |
| `tv_search_test.go` | whole | `store` | – |
| `tv_season_search_api_test.go` | whole | `store` | `CreateIndexer` |
| `tv_season_search_test.go` | whole | `store` | `CreateIndexer`, `clock`, `searchTVSeason`, `setTVEpisodeMonitoring` |
| `tv_startup_test.go` | whole | `downloadDir`, `store` | `enqueue`, `inspectTVImport` |
| `tv_timeout_test.go` | whole | `files`, `store` | `enqueue`, `reserveIndexerRequest` |
| `tv_torrent_worker_test.go` | whole | `downloadDir`, `store` | `enqueue` |
| `tv_vanish_holds_test.go` | whole | `downloadDir`, `store` | `recordClientAbsences` |
| `tv_workflow_test.go` | whole | – | – |
| `upstreams.go` | split | `acquisition`, `downloader`, `keepCompleted`, `keepFailed`, `store` | – |
| `upstreams_test.go` | whole | – | – |
| `user_request_approval_test.go` | whole | `store` | `ApproveUserRequest`, `WithdrawUserRequest` |
| `user_request_auto_approval_test.go` | whole | `store` | `CreateUserRequest`, `WithdrawUserRequest`, `clock`, `ensureTVRequestSlot` |
| `user_request_create_test.go` | whole | `store` | `ApproveUserRequest`, `CreateUserRequest` |
| `user_request_denial_test.go` | whole | `store` | `ApproveUserRequest`, `CreateUserRequest`, `DeclineUserRequest`, `GetUserRequest` |
| `user_request_fulfil_job_test.go` | whole | – | – |
| `user_request_handlers_test.go` | whole | – | `DeclineUserRequest`, `GetUserRequest`, `ListUserRequests`, `WithdrawUserRequest` |
| `user_request_notification_test.go` | whole | – | – |
| `user_request_policy_test.go` | whole | – | – |
| `user_request_quota_read_test.go` | whole | `now`, `store` | `GetMyRequestQuota`, `GetUserRequestQuota` |
| `user_request_retry_test.go` | whole | – | – |
| `user_request_tv_execute_test.go` | whole | `store` | – |
| `user_request_tv_plan_test.go` | whole | `store` | – |
| `user_request_tv_search_test.go` | whole | – | – |
| `workflow_test.go` | whole | `downloader`, `store` | `Authenticate`, `Execute`, `Login` |

### `internal/domain/acquisition` (R6)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `backlog_rules.go` | whole | `store` | `clock`, `transact`, `wantedQueries` |
| `backlog_scheduler.go` | whole | `budgetOverride`, `server`, `store` | `clock`, `enqueue`, `schedules`, `transact` |
| `cardigann_captcha.go` | whole | `store` | `outboundIndexer` |
| `cardigann_indexer.go` | whole | `store` | – |
| `cardigann_session.go` | whole | `store` | – |
| `definition_feeds.go` | whole | `store` | `transact` |
| `definition_health.go` | whole | `store` | – |
| `indexer_health.go` | whole | `store` | – |
| `indexer_jobs.go` | split | `store` | `addAutograbWorkers`, `autograb`, `downloadSpace`, `outboundIndexer` |
| `indexer_memo.go` | whole | – | – |
| `indexer_memo_test.go` | whole | – | – |
| `indexer_rate.go` | whole | `limits`, `store` | `clock` |
| `indexer_search.go` | split | `acquisition`, `now`, `queryMemo`, `store` | `autograb`, `downloadSpace`, `outboundIndexer`, `withTorrentSpace` |
| `indexers.go` | whole | `store` | `schedules`, `transact` |
| `irc.go` | whole | `irc`, `nodeID`, `store` | – |
| `irc_api.go` | whole | `store` | `transact` |
| `irc_definitions.go` | whole | `store` | – |
| `irc_facts.go` | whole | – | – |
| `native_indexer.go` | whole | `store` | `outboundIndexer` |
| `rss_indexer.go` | whole | `store` | `outboundIndexer` |

### `internal/domain/downloads` (R7)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `download_actions.go` | whole | `store` | `clock`, `promoteFallback`, `resolveDownloadHolds` |
| `download_cleanup.go` | whole | `downloadDir`, `downloader`, `files`, `keepCompleted`, `keepFailed`, `rootMu`, `server`, `store` | `enqueue` |
| `download_client_actions.go` | whole | `store` | – |
| `download_client_poll.go` | whole | `clientSnapshots`, `downloader`, `store` | `clock`, `resolveDownloadHolds`, `schedules` |
| `download_client_selection.go` | whole | – | – |
| `download_clients.go` | whole | `blackholeOwner`, `downloadDir`, `store`, `torrent` | `schedules`, `transact` |
| `download_content_metadata.go` | whole | `store` | – |
| `download_housekeeping.go` | whole | `clientSnapshots`, `downloadDir`, `downloader`, `store` | `clock` |
| `download_policy.go` | split | `clientSnapshots`, `store` | – |
| `download_policy_settings.go` | whole | `store` | `transact` |
| `download_processing_api.go` | split | `server`, `store` | `enqueue`, `transact` |
| `download_staging.go` | split | `downloadDir`, `files`, `store` | `enqueue` |
| `download_targets.go` | split | `store` | `clock` |
| `download_unmanaged.go` | whole | – | – |
| `freespace.go` | whole | `downloader`, `store` | `transact` |
| `path_mappings.go` | whole | `store` | `transact` |
| `profile_blocklist.go` | whole | `store` | `transact` |
| `seeding_rules.go` | whole | `store` | `transact` |
| `torrent_blackhole.go` | whole | `blackholeOwner`, `downloadDir`, `store` | `fetchManagedPayload` |
| `torrent_deluge.go` | whole | – | – |
| `torrent_rtorrent.go` | whole | – | – |
| `torrent_seeding.go` | split | `downloadDir`, `server`, `store` | `clock`, `enqueue`, `queueItemSearch` |
| `torrent_transmission.go` | whole | – | – |
| `torrent_workflow.go` | whole | `downloadDir`, `files` | `fetchManagedPayload` |

### `internal/domain/evaluation` (R6)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `decision.go` | whole | `store` | `recordScopeDenied` |
| `decision_prune.go` | whole | – | – |
| `profile_eval.go` | split | – | – |
| `profile_tests.go` | split | `store` | – |

### `internal/domain/identity` (R5)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `apikey.go` | whole | `store` | – |
| `audit.go` | split | `auditRetentionDays`, `store` | – |
| `auth.go` | whole | `now`, `oidc`, `server`, `setupURLs`, `store` | – |
| `auth_bootstrap.go` | split | `localHTTPURL`, `now`, `setupURLs`, `store` | – |
| `auth_device.go` | whole | `now`, `store` | – |
| `auth_forward.go` | whole | `forward`, `now`, `store` | – |
| `auth_library_groups.go` | whole | `store` | – |
| `auth_media_server.go` | whole | `mediaServers`, `now`, `server`, `store` | – |
| `auth_native.go` | whole | `now`, `store` | – |
| `auth_oidc.go` | whole | `localHTTPURL`, `now`, `oidc`, `store` | – |
| `auth_pairing.go` | whole | `now`, `server` | – |
| `auth_password.go` | whole | `breachedOnlineURL`, `store` | – |
| `auth_roles.go` | whole | `auditRetentionDays`, `localHTTPURL`, `loopbackOnly`, `mediaServers`, `now`, `oidc`, `setupURLs` | – |
| `auth_scopes.go` | whole | `now`, `permissions`, `store` | – |
| `auth_targets.go` | split | `store` | `scanEventVisible` |
| `auth_throttle.go` | whole | `now`, `store` | – |
| `auth_users.go` | whole | `now`, `store` | – |
| `lan_access.go` | split | `lan`, `localHTTPURL`, `loopbackOnly`, `server` | – |
| `local_pairing.go` | whole | `localPairing`, `now`, `server`, `store` | – |
| `service_account_cli.go` | whole | – | – |
| `totp.go` | whole | `now` | – |

### `internal/domain/importing` (R7)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `import_events.go` | whole | – | – |
| `import_outcome.go` | whole | – | – |
| `import_reason_policy.go` | whole | `store` | `transact` |
| `import_sample.go` | split | `downloadDir`, `scans`, `store` | – |
| `import_targets.go` | split | `adoption`, `store` | – |
| `import_transfer.go` | split | `files`, `rootMu`, `store` | `enqueue` |
| `import_upgrade.go` | whole | `rootMu`, `store` | `enqueue` |
| `library_keys.go` | split | `nodeID`, `store` | – |
| `metadata_writers.go` | whole | `adoption`, `rootMu`, `stateDir`, `store` | `SuppressWatch`, `enqueue`, `transact` |
| `recycle_bin.go` | whole | `downloadDir`, `rootMu`, `stateDir`, `store` | `transact` |

### `internal/domain/library` (R7)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `catalog_subtitles.go` | whole | `scans`, `store` | – |
| `import_lists.go` | split | `store` | `clock`, `queueRequestTVSearch` |
| `import_lists_api.go` | split | `store` | `recordScopeDenied`, `transact` |
| `library_adoption.go` | split | `acquisition`, `adoption`, `rootMu`, `store` | – |
| `probe_cache.go` | whole | `scans`, `store` | `storeProbe` |
| `probe_facts.go` | split | – | – |
| `rootfolder.go` | split | `adoption`, `downloadDir`, `rootMu`, `stateDir`, `store` | – |
| `rootfolder_bootstrap.go` | whole | `downloadDir`, `stateDir`, `store` | `ensureTVRequestSlot`, `setupTVMonitoringRoot` |
| `scan.go` | split | `rootMu`, `scans`, `store` | `linkTVFile`, `transact` |
| `scan_api.go` | split | `rootMu`, `scans`, `store` | `missingTVFiles`, `recordScopeDenied` |
| `scan_postgres.go` | whole | `scans`, `store` | – |
| `wanted.go` | whole | `store` | `clock`, `recordScopeDenied` |

### `internal/domain/metadata` (R6)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `discovery.go` | split | `discoverer`, `store` | `recordRequestDenied` |
| `mapping_datasets.go` | split | `store` | `transact` |
| `metadata_attribution.go` | whole | `tmdb`, `tvdb` | – |
| `metadata_credentials.go` | whole | `store` | `transact` |
| `metadata_refresh.go` | split | `metadataGates`, `store`, `tmdb`, `tvAssembler`, `tvdb` | `clock` |
| `metadata_sources.go` | split | `discoverer`, `metadataGates`, `metadataValidators`, `now`, `observability`, `tmdb`, `tvAssembler`, `tvdb` | `clock`, `rateLimiter`, `transact` |
| `metadata_terms.go` | whole | `store` | – |

### `internal/domain/naming` (R7)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `naming.go` | whole | `rootMu`, `store` | – |
| `naming_preview.go` | split | `store` | – |
| `naming_rename_apply.go` | whole | `rootMu`, `store` | `SuppressWatch` |
| `naming_rename_plan.go` | split | `rootMu`, `store` | – |
| `naming_settings.go` | whole | `settingsPreview` | – |

### `internal/domain/profiles` (R6)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `delay.go` | whole | `store` | `recordScopeDenied`, `scheduleResolve`, `transact` |
| `media_settings.go` | split | `store` | `resolveTVHolds`, `scheduleResolve`, `transact` |
| `profile.go` | whole | `store` | `resolveTVHolds`, `transact` |
| `profile_databases.go` | whole | `store` | `transact` |
| `profile_entities.go` | whole | `store` | `transact` |
| `profile_extension_add.go` | whole | `store` | `transact` |
| `profile_listings.go` | whole | `store` | – |
| `profile_notifications.go` | whole | – | – |
| `profile_preset_apply.go` | split | `rootMu`, `store` | `transact` |
| `profile_presets.go` | whole | `store` | – |
| `profile_preview.go` | whole | `store` | – |
| `profile_publish.go` | whole | `store` | `transact` |
| `size.go` | whole | `store` | `transact` |

### `internal/domain/request` (R5)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `issues.go` | whole | `store` | `clock`, `transact` |
| `request_discovery.go` | split | `store`, `tmdb`, `tvdb` | `recordRequestDenied` |
| `request_policy.go` | whole | – | – |
| `request_policy_admin.go` | whole | `store` | `recordScopeDenied`, `userChange` |
| `request_policy_test.go` | whole | – | – |
| `user_request_approval.go` | split | – | `recordRequestDenied`, `transact` |
| `user_request_create.go` | whole | – | `clock`, `recordRequestDenied`, `transact` |
| `user_request_external.go` | split | `server`, `store`, `tmdb`, `tvAssembler`, `tvdb` | `enqueue`, `lookupMovie`, `projectSceneMappings`, `trackTVSeries` |
| `user_request_fulfil_job.go` | whole | `store` | – |
| `user_request_lifecycle.go` | whole | – | `recordRequestDenied`, `transact` |
| `user_request_notification.go` | whole | `store` | – |
| `user_request_query.go` | whole | `store` | `recordRequestDenied` |
| `user_request_quota_read.go` | whole | `store` | `clock`, `recordRequestDenied` |
| `user_request_retry.go` | whole | – | `recordRequestDenied`, `transact` |
| `user_request_slots.go` | whole | `store` | `recordRequestDenied` |
| `user_request_tv_search.go` | split | `server`, `store` | `clock`, `enqueue` |
| `user_request_view.go` | whole | `store` | – |

### `internal/domain/settingspreview` (R7)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `settings_preview.go` | split | `settingsPreview` | – |

### `internal/kinds/movie` (R8)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `autograb.go` | split | `store` | `downloadSpace`, `startGrab`, `withTorrentSpace` |
| `decision_grab.go` | whole | – | – |
| `movie_catalog.go` | whole | – | – |
| `movie_metadata.go` | whole | `acquisition`, `tmdb` | – |
| `movie_metadata_search.go` | whole | `tmdb` | – |
| `workflow.go` | split | `acquisition`, `adoption`, `downloadDir`, `downloader`, `files`, `rootMu`, `stateDir`, `store` | `SuppressWatch`, `checkSample`, `clock`, `downloadSpace` |

### `internal/kinds/tv` (R8)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `scan_tv.go` | whole | `store` | – |
| `tv_autograb.go` | split | `server`, `store` | `enqueue` |
| `tv_catalog.go` | whole | `store`, `tmdb`, `tvAssembler`, `tvdb` | `projectSceneMappings`, `trackTVSeries` |
| `tv_daily.go` | whole | – | – |
| `tv_download_worker.go` | whole | `downloadDir`, `downloader`, `store` | `enqueue`, `fetchManagedPayload`, `planFailedUsenetCleanup`, `requestTargetRedownloads` |
| `tv_downloads.go` | whole | `store` | – |
| `tv_grab.go` | whole | `server`, `store` | `clock`, `enqueue` |
| `tv_health.go` | whole | `downloadDir`, `downloader`, `store` | – |
| `tv_import_plan.go` | whole | `files` | `inspectPayload`, `inspectStaged`, `staged` |
| `tv_import_recovery.go` | whole | `downloadDir`, `files`, `store` | – |
| `tv_import_retry.go` | whole | `server` | `enqueue` |
| `tv_import_worker.go` | whole | `adoption`, `rootMu`, `store` | `checkSample`, `clock`, `enqueueMetadata`, `observeImportedSubtitles` |
| `tv_library_import.go` | whole | `rootMu`, `store` | `enqueueScan` |
| `tv_monitoring.go` | whole | `store` | `clock`, `runRefresh`, `wantedQueries` |
| `tv_monitoring_root.go` | whole | `store` | `validateRootLocation` |
| `tv_notification_events.go` | whole | – | – |
| `tv_pack_autograb.go` | whole | `store` | – |
| `tv_pack_completion.go` | whole | `store` | `planImportedUsenetCleanup` |
| `tv_pack_grab.go` | whole | `store` | `clock` |
| `tv_pack_grab_api.go` | whole | `store` | – |
| `tv_pack_import_plan.go` | whole | `downloadDir`, `stateDir` | `clock` |
| `tv_pack_import_refusal.go` | whole | `store` | `planFailedUsenetCleanup` |
| `tv_pack_import_worker.go` | whole | `adoption`, `downloader`, `files`, `rootMu`, `store` | `SuppressWatch`, `enqueueMetadata`, `holdPackTitle` |
| `tv_pack_retry.go` | whole | `store` | – |
| `tv_pack_status.go` | whole | `store` | – |
| `tv_pack_worker.go` | whole | `downloadDir`, `downloader`, `store` | `downloadSpace`, `fetchIndexerPayload`, `planFailedUsenetCleanup` |
| `tv_scene_titles.go` | whole | – | – |
| `tv_search.go` | whole | `server`, `store` | `clock`, `enqueue`, `indexerCaps`, `indexerPages` |
| `tv_season_evaluation.go` | whole | – | – |
| `tv_season_search.go` | whole | `store` | `clock`, `indexerCaps`, `indexerPages`, `outboundIndexer` |
| `tv_season_search_api.go` | whole | `server`, `store` | `clock`, `enqueue` |
| `tv_torrent_worker.go` | whole | – | `fetchManagedPayload`, `torrentClient` |
| `user_request_tv_execute.go` | whole | – | – |
| `user_request_tv_plan.go` | whole | – | – |

### `internal/platform/backup/service` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `backup_health.go` | whole | – | – |
| `backup_jobs.go` | split | `adoption`, `backups`, `rootMu`, `stateDir`, `store` | – |
| `backup_service.go` | whole | `backups`, `stateDir`, `store` | – |
| `backup_settings.go` | whole | `store` | `userChange` |

### `internal/platform/health` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `health.go` | split | `downloadDir`, `downloader`, `integrityFailed`, `notifications`, `observability`, `store` | `expiringServiceKeys`, `externalBackupAcknowledged`, `indexerBudgets`, `pluginHealthChecks` |

### `internal/platform/housekeeping` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `housekeeping.go` | split | `backups`, `now`, `stateDir`, `store` | `purgeRecycleBins`, `rateLimiter`, `registerClientCleanup`, `registerDownloadHousekeeping` |

### `internal/platform/httpx/settings` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `outbound_http.go` | split | `acquisition`, `nodeID`, `notifications`, `store`, `tmdb`, `tvdb` | `awaitIndexerSlot`, `cardigannIndexer`, `nativeIndexer`, `transact` |

### `internal/platform/node` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `nodes.go` | whole | `node`, `nodeDone`, `nodeStop`, `store` | – |

### `internal/platform/notify` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `notification_deliveries.go` | whole | `notifications`, `store` | `recordScopeDenied` |
| `notification_events.go` | split | `notifications`, `server`, `store` | `notifyDiscardedFulfilment`, `requestAudience` |
| `notification_targets.go` | whole | `notifications` | `recordScopeDenied`, `transact` |

### `internal/platform/plugins/service` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `plugins.go` | whole | `nodeID`, `plugins`, `stateDir`, `store` | – |
| `plugins_api.go` | whole | `plugins` | – |

### `internal/platform/schedule` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `schedules.go` | split | `backups`, `node`, `observability`, `profileDefaults`, `scheduler`, `schedulerDone`, `schedulerOnce`, `schedulerStop`, `store` | `backlogRuleChanged`, `syncDownloadClientPoll`, `syncIndexerSchedule` |

### `internal/platform/store` (R4)

| Source file | Assignment | App fields selected | Cross-owner calls found |
|---|---|---|---|
| `changelog.go` | split | `store`, `tailer`, `tailerDone`, `tailerStop` | `pluginChanges` |
| `integrity.go` | whole | `integrityFailed`, `marker`, `stateDir`, `store` | – |
