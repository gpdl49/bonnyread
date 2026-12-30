# Platform conformance

SQLite tests use file-backed databases in disposable state directories.
PostgreSQL cases use disposable schemas and separate pools for peers. Both
use synthetic jobs and the production migrations. SQLite uses one running
server with additional connections where the test exercises database contention.

| Test | Requirements | Evidence |
| --- | --- | --- |
| `TestSQLiteConformanceSchemaVersions` | PLT-001, PLT-027, PLT-112, D22 | The embedded Atlas version list matches the applied catalog ledger used in backup manifests. |
| `TestPlatformStoreConformance/transaction` | PLT-027–028, PLT-037, PLT-063, PLT-066–067, D22 | River claims the committed enqueue. Aborted enqueue leaves no catalog, queue, or event rows. Failure at River completion rolls back the domain update, follow-up and event. A successful retry commits all of them and the completion. |
| `TestPlatformStoreConformance/pending_dedupe` | PLT-030, D22 | River reuses the matching scheduled row in an application transaction. Rollback releases its uniqueness key. A distinct target is admitted. |
| `TestPlatformWorkflowFollowUpDedupe`, `TestPlatformWorkflowSelfRescheduling` | PLT-030, D22 | Duplicate available, scheduled, retryable and applicable running jobs reuse their IDs without publishing another queued event. A legacy pending job without a River uniqueness key also dedupes. Submit and observe each complete a three-job chain with one successor per attempt. |
| `TestSQLiteConformanceSubjectSerialization`, `TestPlatformStoreConformance/subject_fence` | PLT-033, PLT-035–037, D22 | The single worker slot holds another job for the subject pending. An older generation cannot complete even if its River row still says running. |
| `TestPlatformStoreConformance/cancellation_fence`, `TestSQLiteConformanceWorkerTimeout` | PLT-037, PLT-040–041, D22 | A committed River cancellation request closes the fence before worker notification. A worker with an expired River context cannot commit. |
| `TestSQLiteConformanceHardRestart` | PLT-024 (storage guard), PLT-036–037, D22 | SIGKILL during the transaction releases the directory lock and rolls back partial writes. The test makes the interrupted job eligible for immediate retry after rescue. River still elects a new maintenance leader, rescues the job and claims the retry. The old attempt is fenced before the subject advances, and replay commits once. |
| `TestSQLiteConformanceWriterLockAndBusy` | PLT-005, PLT-008, PLT-024 (storage guard) | The process and offline commands use the same flock. A separate connection sees committed data in WAL mode and gets SQLite's busy result when contending for the write transaction. |
| `TestSQLiteConformanceBackupWhileRunning` | PLT-108–109, D22 | An archive contains the running job and its subject claim from WAL. Checkpoint and truncate succeed while the job is in flight, and the job's later completion and event appear only in the live database. |

The existing application hard-restart tests exercise filesystem import replay on
River's unmodified rescue interval. Run them with
`BONNYREAD_TEST_PROCESS_REPLAY=1 go test ./internal/app -run '^TestHardRestart'`.

## First-live dedupe policy

| Action under the `first_live` River kind | Policy |
| --- | --- |
| Submit, observe | WhilePending |
| Search, import, reindex | WhilePendingOrRunning |

The logical key is action, movie ID, target, and owner. Movie
search, submit and observe jobs run on the default queue. Library file work runs on
`io`, and TV and extraction jobs have their own queues (`workQueue` in
`internal/app/commands.go`). Pending includes available, scheduled, retryable, and River's explicit
pending state. River v0.51.2 requires running in its uniqueness state list, so
submit and observe include the matching running predecessor's ID in the River
args for a successor. The application checks pending rows by logical key inside
the same SQLite write transaction, including rows from before dedupe was added.

## E1.4 coordination checks

| Area | Checks | Evidence on SQLite and PostgreSQL 15 |
| --- | --- | --- |
| Claims and recovery | `TestPlatformStoreConformance`, `TestSQLiteConformanceHardRestart`, `TestPostgresConformancePeerRescue` | Two claimants compete for one River row. The winning attempt is persisted once. A replacement fences stale completion. SQLite exercises a killed process, and PostgreSQL exercises maintenance and replay on a peer after aging an abandoned attempt. |
| Dedupe | `TestPlatformConcurrentWorkflowDedupe`, `TestPlatformWorkflowFollowUpDedupe`, `TestPlatformWorkflowSelfRescheduling` | Concurrent enqueue returns one scheduled ID and publishes one event. The workflow tests cover pending and applicable running states, legacy rows and successor chains. |
| Leases | `TestLeaseProtocol`, `TestLeaseSpreadRule`, `TestLeaseHoldStopsWithoutRenewal`, `TestLeasePruneExpired`, `TestSupervisorLeaseHandover`, `TestPostgresWatcherLeasesSpreadAndWake` | PLT-055–061. `internal/platform/lease` is the platform lease API, and the library watcher is one of its clients. Leases use database time on both engines (PLT-006). Competing holders get one live token. Renewal, expiry, takeover, stale renew, release and `Fence` check ownership, and an expired lease stops fencing even before anyone takes it. A holder that cannot renew stops its work within 2/3 of the TTL. In a pool, a node takes a free lease only while it holds at most `ceil(wanted / live members)`, and renewal sheds the excess. Six leases move from one member to 2/2/2 when two members join, and to 3/3 when one leaves or its node row stops. PostgreSQL also exercises application watchers balancing across three nodes and waking each other. |
| Row claims | `TestRowClaim...`, `TestClearanceClaimSerializesHostAndRespectsSolverCapacity`, `TestPostgresClearanceClaimAcrossNodes` | PLT-062 with two connection pools acting as nodes: one holder at a time, waiters skip completed work, the holder re-reads after claiming, an expired claim is taken over, a stale holder cannot release its successor, a waiter returns at its deadline, a cancelled holder releases and a capacity guard spans rows. Solver clearance uses this claim and names the node ID in `lock_holder`. Cardigann tracker logins (ACQ-120) use the same claim on their `indexer_sessions` row (`internal/domain/acquisition/managed/cardigann_session.go`). |
| Concurrency keys | `TestTitleKeySerializes`, `TestRootKeyLimit`, `TestRing` in `internal/platform/jobkey`, `TestPlatformLibraryKeys`, `TestLibraryActionsUseIOQueue` | PLT-033, IMP-093, IMP-094, DLD-072. A key has `limit` slots in `concurrency_slots`; an attempt (`job:<id>:<attempt>:<node>`) claims one with a conditional update on database time, renews it every 20 s and releases it when the job ends. A slot whose holder stops renewing expires after 60 s. On two pools or nodes: a one-slot title key admits one attempt and the other snoozes without spending an attempt; the same attempt can re-enter; after expiry the other node takes over, and the stale attempt's completion check (in the commit transaction, row-locked on PostgreSQL) and renewal fail, and its release does not free the new holder. A root key with limit 2 admits two attempts across nodes and a third waits, then snoozes. Extraction holds `io:extract:<node>`, so it stays at one per node while the `io` queue has two workers. Library actions (movie and TV import, their Clean step, metadata writes, reindex, TV pack import) run in `io`. |
| Schedules | `TestPlatformScheduler`, `TestPlatformSchedulerConcurrentNodes`, `TestPlatformSchedulerLoop`, `TestPlatformSchedulerSystemSchedules`, `TestSpecAndJitter`, `TestPlatformIndexerScheduleHandover`, `TestPlatformStoreConformance/periodic_schedule` | PLT-046–054. `internal/platform/schedule` keeps schedules as rows that every worker's loop claims (`FOR UPDATE SKIP LOCKED` on PostgreSQL) and turns into River jobs. A schedule missed for hours enqueues once and resumes from database `now()`, whichever node claims it. `skip` blocks while the last job is pending or running; `queue_one` admits one pending job behind a running one. Interval jitter is `hash(key) mod jitter_pct` of the period. Cron specs use `netresearch/go-cron` in the schedule's zone, falling back to the server zone. Manual schedules never become due. Run-now enqueues at interactive priority, promotes a pending job instead of duplicating it, and moves the next run only for kinds that ask. Specs are checked against per-kind bounds at write time. Per-node schedules go to the node's queue, only that node enqueues them, they are deleted on clean stop and housekeeping prunes those of nodes idle for a day. Boot upserts system schedules without overwriting a user override or moving the next run. Two PostgreSQL nodes dispatching 20 due rows concurrently enqueue each exactly once, and a commit on one node wakes the other's loop through `bonnyread_sched`. Indexer RSS polls (`rss:indexer:<id>`, 20 % jitter, `skip`) and daily housekeeping (`system:housekeeping`, `15 4 * * *` UTC) run from the scheduler; the handover test covers coalescing, a peer leaving a future run alone and a pending RSS job absorbing a due run. Alerts, health checks (`health:<check>`, pruned when a check goes), indexer dispatch and automatic search, TV import recovery, library scans, backups (cron on their UTC slot boundaries; disabled on PostgreSQL) and the identity prunes are system schedules too; kinds carry their River queue, attempts and uniqueness, and `RunOnStart` keeps the boot runs the River periodic jobs had (`TestPlatformSchedulerSystemSchedules`). No River periodic jobs remain. The legacy `indexer_schedules` and `indexer_usages` tables are dropped under D25 (`TestIndexerTablesDropUpgrade`). | |
| Rate limits | `TestIndexerBudgetAcrossConnectionsAndRestart`, `TestPlatformIndexerCooldownAndReservedQuota`, `TestRateLimit...` in `internal/platform/ratelimit`, `TestIndexerBudgetClasses`, `TestIndexerQueryMemo`, `TestIndexerIRCStretchesRSS` | The indexer limiter uses the shared rate keys (`acq:indexer:<id>`). Query and grab budget accounting and RSS quota reservation are visible across connections, and usage persists across reopen; on PostgreSQL slot spacing and cooldown are also shared, on database time. `TestIndexerRateBudgetsKeepUsageAndPrune` checks that usage survives a window change and that pruning removes old buckets. The shared rate-key limiter (PLT-126–132) runs on SQLite and on PostgreSQL with two pools and stores as two nodes: spacing and quotas are shared, lane reserves keep interactive capacity, a cooldown set on one node is honoured by the other, `ErrBudget.RetryAt` follows the first expiring bucket, per_node keys stay isolated and usage survives reopen. Budget classes follow ACQ-066 with the OPN-004 defaults: RSS keeps `ceil(window / interval)` polls, interactive use keeps 25 % of the query budget, automatic searches use the rest and backlog at most half of it; grabs have their own budget that lane reserves do not shape. `Budget.Available` (`App.IndexerBudget`, ACQ-068) reports what a class may still use and when capacity next frees, without consuming it. Identical queries are coalesced and memoized for 10 minutes per node, never for RSS (ACQ-085). While the IRC facet is ok the RSS interval is ×4; leaving ok restores it and enqueues a high-priority catch-up (ACQ-095). Deleting an indexer deletes its rate key and usage. `indexer_states.next_slot_ms` is dropped under D25 (`TestIndexerNextSlotDropUpgrade`). |
| Nodes and capability routing | `TestPlatformNodeRegistry`, `TestPlatformCapabilityRouting`, `TestPlatformNodeRegistration` | PLT-025, PLT-034, ARC-029, ARC-053–056, DEP-046. Nodes upsert their row with version, schema version, roles and detected tools and heartbeat on database time. A node is live within 30 s of its heartbeat and not after a clean stop. A heartbeat re-registers a pruned row, and housekeeping deletes rows idle for a day. Two live versions raise `platform.mixed_versions`. A job in a `tool_<tools>` queue that waits more than five minutes with no live worker advertising its tools raises `platform.tool_missing`. On PostgreSQL a node without the tool runs and never claims that job, and the node that advertises the tool runs it. An `api`-only node registers but does not start River workers or watchers. |
| Change log | `TestPostgresChangeLogOutOfOrderCommit`, `TestPostgresChangeTailerWakesOnDoorbell`, `TestChangeLogSQLiteOrderAuditAndBounds`, `TestPlatformChangeLogResumeAndLag`, `TestEventStreamUsesOpaqueCursorsAndWakes` | PLT-067–070. Two stores write out of order: a writer that took a lower sequence commits after a later one. Neither node delivers the later row until the earlier commits, then both deliver them in `(txid, seq)` order, and an SSE ID from one node resumes on the other. A commit on one node rings `bonnyread_events` on the other and its tailer delivers the row. An open writer holding back a commit raises `platform.event_log_lag`, which clears after it ends. Rows record origin node and audience permission; streams skip changes whose permission the principal lacks. SQLite orders by sequence alone and reports no lag. |
| Ephemeral changes | `TestEphemeralChangesSkipTheLog`, `TestPostgresEphemeralChangesReachPeers`, `TestEventStreamDeliversEphemeralChangesWithoutIDs`, `TestPlatformReadinessAndEphemeralProgress` | PLT-071. Download progress is published without writing `events`: in-process subscribers get it directly, and on PostgreSQL other nodes in the same schema get it as a `NOTIFY bonnyread_events` payload (a node ignores its own notices). Payloads over 7,500 bytes send a `resync` notice for the topic instead. Streams send ephemeral changes without an SSE `id`, filtered by topic and audience permission. |
| Readiness | `TestPlatformReadinessAndEphemeralProgress` | ARC-031, PLT-095, PLT-026 step 1. `/readyz` fails while the node drains (`BONNYREAD_READINESS_DRAIN` delays shutdown after SIGTERM), when the database is unreachable, and on PostgreSQL after start until the LISTEN session is subscribed (`listener_down`). |
| Multi-process cluster | `TestPostgresMultiProcessCluster` | E1.4 with two worker nodes as separate OS processes on one PostgreSQL schema, plus a third process that publishes. Both register in `nodes`, become ready only once their LISTEN session subscribes, receive an ephemeral change from the third process through `NOTIFY bonnyread_events`, and over three due runs the two schedulers enqueue a system schedule exactly once each time and a worker completes it. The two processes then race for one lease through `internal/platform/lease`: one holds it and the other is refused; after a release the other takes it over with a higher fencing token, and the former holder's renew fails (PLT-055–058). They share one global rate key through the application limiter: drawing four requests each from a quota of five grants five in total, with database-time slots at least the 300 ms interval apart across processes, and a cooldown set by one process denies the other (PLT-126–131). They race for one library title key (`internal/platform/jobkey`): one holds it, the other is refused until the holder releases it, and three attempts on one root with a limit of two get two slots across the processes (PLT-033, IMP-093, IMP-094). The in-process conformance tests above use two connection pools; this one has no shared memory between nodes. |

The existing `go` and `postgres` jobs in the Check workflow run these tests
with the race detector. The latter provisions PostgreSQL 15. For a local
run, set `BONNYREAD_TEST_POSTGRES_DSN` to a disposable PostgreSQL 15 database
whose user can create schemas. The PostgreSQL cases skip when it is unset.

```sh
go test -race -count=1 ./internal/platform/store ./internal/app ./internal/domain/library/scan \
  ./internal/platform/claim ./internal/platform/httpx/settings ./internal/platform/node ./internal/platform/lease ./internal/platform/jobkey \
  ./internal/platform/schedule ./internal/platform/ratelimit ./internal/api \
  -run 'TestRowClaim|TestRateLimit|Test(PostgresClearance|ClearanceClaim|SQLiteConformanceHardRestart|PostgresConformancePeerRescue|LeaseProtocol|PostgresWatcherLeasesSpreadAndWake|IndexerBudgetAcross|PostgresChange|ChangeLog|Lease|SpecAndJitter|Ephemeral|PostgresEphemeral|EventStream|IndexerTablesDrop|IndexerNextSlotDrop|IndexerBudgetClasses|IndexerQueryMemo|IndexerIRCStretchesRSS|DefaultNodeIDPersists|TitleKeySerializes|RootKeyLimit|Ring|LibraryActionsUseIOQueue)|TestPlatform(Library|Store|Concurrent|Workflow|Indexer|ChangeLog|Node|Capability|Scheduler|Readiness)|TestPostgresMultiProcessCluster'
```

These checks cover the River, watcher, lease, scheduler, node, change-log and
rate-key implementations. Watcher leases use database time on both engines. River
row claims and attempt fencing guard persisted effects. Jobs for the same
subject on different PostgreSQL workers can still overlap before a fenced write,
except library jobs, which hold their title's concurrency key for the whole
Plan and Execute (PLT-033, IMP-093).

### Change-log delivery

The PostgreSQL watermark is `pg_snapshot_xmin(pg_current_snapshot())`, which
covers every transaction on the server, including other databases. A
long-running transaction anywhere on the server therefore delays SSE delivery
without losing rows; `platform.event_log_lag` and
`bonnyread_event_log_lag_seconds` report it. `txid` is stored as a `bigint`
holding the 64-bit `pg_current_xact_id()` value. Catalog writes still take
the shared row lock in `store.Transact`, so publishes through it commit in
sequence order today; the watermark keeps delivery safe for writers that do
not take that lock. SSE IDs stay decimal strings: a bare sequence on SQLite
and for rows written before this change, otherwise the transaction ID
followed by a 19-digit sequence.

## E1.5 and E1.6 upgrade and copy checks

| Area | Checks | Evidence |
| --- | --- | --- |
| `db copy` (E1.6, ARC-018) | `TestDatabaseCopyPostgres`, `TestDatabaseCopyRefusesActiveSQLite`, `TestCopyUpgradesAnOlderSQLiteSnapshot` | The command refuses an active writer, an unmigrated target and a target with modified seeds or rows. A row-dropping trigger fails count verification and rolls back. Catalog rows, events and River jobs, their dedupe keys and sequences arrive intact. A snapshot at the first migration is upgraded on scratch and copied without changing the source. |
| Populated TV, subtitle and request data (E1.6, RDM-001) | `TestPopulatedTVSubtitleRequestUpgradeAndCopyAcrossEngines` | One fixture writes series, seasons, episodes, external and alternate IDs, titles, title and item slots, TV searches and downloads, catalog files and links, embedded and downloaded subtitles, users, requests in every status and request scopes at `20261222045000`. The test then compares every catalog table, column by column, in four databases: the SQLite catalog upgraded through every later migration, PostgreSQL upgraded through the same migrations, `db copy` from the older SQLite snapshot and `db copy` at the current schema after request quotas, TV follows, subtitle sidecars and the newer request columns are written. Only migration-seeded timestamps may differ between the two upgrades. Request IDs continue above a deleted SQLite high-water mark, and the application reads the copied catalog through its edges. |
| Rolling upgrade (E1.5, ARC-049–050) | `TestPostgresRollingUpgrade`, `TestPostgresRollingUpgradeKeepsPopulatedTVSubtitleRequestRows` | Old and new nodes claim River jobs on either side of a synthetic expand migration, a restart tolerates the unknown expand and an older node refuses an unknown contract. With populated TV, subtitle and request rows, a node on this build keeps reading every domain table and approves, creates and scopes requests, adds subtitles and updates item slots while a newer node fills new columns and a new table. A restart of this build reads the mixed rows. |

Timestamps compare at PostgreSQL's microsecond precision. The comparison reads
rows with its own engine-neutral normaliser rather than the backup package's
row reader. The PostgreSQL cases run in the `postgres` job of the Check
workflow and skip without `BONNYREAD_TEST_POSTGRES_DSN`. They use disposable
schemas and temporary SQLite directories.

```sh
go test -race -count=1 ./internal/platform/store ./cmd/bonnyread \
  -run 'Test(DatabaseCopy|CopyUpgrades|PopulatedTVSubtitleRequest|PostgresRollingUpgrade)'
```

The rolling-upgrade checks use a synthetic newer migration directory, because
there is no previous P1 release binary or tag to run beside this build. The
oasdiff half of E1.5 is `scripts/check-api-compatibility` in the
`api-compatibility` job.

## Movies on the unified catalog (RDM-005, D20)

Movies move from the first-live `movies`/`media_files` tables onto
`items(kind=movie)`, `titles`, `title_slots`, `item_slots`, `catalog_files`
and `catalog_file_links` in stacked, expand/contract steps (ARC-049, E1.5).

| Step | State | Evidence |
| --- | --- | --- |
| Expand and project | Done | `movie_catalog_projection` added nullable `movies.item_id`, `media_files.catalog_file_id` and `downloads.item_slot_id` on both engines without a D25 exception (`TestMovieCatalogMigrationIsExpandOnly`). The start-up projection that filled them is replaced by the catch-up projection below. Movie catalog files take part in the shared subtitle scan, so sidecars and embedded stream dispositions are indexed into `subtitles` (RDM-006 items 1–2). |
| Repoint reads | Done | Movies are read through `store.Movie`, a view over the Item (title, year, runtime), its ExternalIDs and its ItemSlot/TitleSlot (slot, monitored, placement). The metadata id is the metadata fixture service's `fixture:` id, else the TMDb id, else the IMDb id, prefixed `library:` for an adopted movie, else `LocalMovieMetadataID` (`TestAdoptBesideTheMonitoredFixtureMovie`). Evaluation (search, RSS, autograb, grab, workflow) reads the quality profile from the TitleSlot and monitoring from the ItemSlot (`TestMovieEvaluationReadsTheTitleSlot`). Incumbent files, scan, the missing-files list, adoption, naming, auth scopes, root-folder references, seeding and metrics read movie files from `catalog_files` (`store.MovieFiles`). `movie_catalog_files` added the file columns and `catalog_file_extras`, expand-only on both engines (`TestMovieCatalogFilesMigrationIsExpandOnly`). |
| Repoint writes | Done | Monitor and adopt call `store.CreateMovie`, which writes the Item, ExternalIDs, Title, TitleSlot and ItemSlot directly. It reuses a movie request's item by TMDb or IMDb id (DOM-027), places the monitored movie in the default movie root and an adopted movie at its files (DOM-043), and refuses a movie that is already in the catalog (`ErrMovieExists`). Any number of movies can be monitored. Without a root or a profile it fails with `ErrMovieHasNoSlot` and writes nothing (`TestCreateMovie`, `TestCreateMovieWithoutRoot`, both engines for the first). Files are written only to `catalog_files`/`catalog_file_links`/`catalog_file_extras` (`store.AddMovieFile`, `MovieFilesChanged`), which bump `ItemSlot.version` with incumbents (DOM-047). |
| Client and job ids | Done | Clients, jobs and the schema address a movie by its item id. The D25 pre-release migration `movie_item_ids` rewrites `movie_id` in place to `item_id` holding the movie item id on `downloads`, `searches`, `blocklists`, `unmapped_files`, `release_decisions` (including the `item_ids` and `gain_item_ids` arrays) and the autograb tables, whose foreign keys now reference `items`, on SQLite and PostgreSQL. A movie that no projecting build saw gets a bare movie item first. Rows naming a missing movie are dropped (NOT NULL) or cleared (nullable). In the same transaction, queued `first_live` and `pending_resolve` jobs get `itemId` for `movieId`, and queued notification jobs get the item id as their movie subject id, which also decides their audience. `TestMovieItemIDsUpgradeRewritesReferences` upgrades a populated pre-change database on both engines. API bodies, events, audit targets and job dedupe and claim keys use the item id (`store.Movie.ID`). The OpenAPI shapes are unchanged (ids are opaque strings, API-010), so oasdiff reports nothing. |
| Remove legacy | Done | The D25 pre-release migration `drop_legacy_movies` drops `movies`, `media_files` and `extra_files` on both engines (`TestDropLegacyMoviesIsPrereleaseException`). Before the drop, in the migration transaction, a Go catch-up projection (`catchUpLegacyMovies`) moves every legacy movie that is not in the catalog yet. It refreshes the item and its TMDb/IMDb ids, creates the Title, TitleSlot and ItemSlot, copies uncopied files with their extras into `catalog_files`, sets coverage and links the movie's downloads. If a movie cannot be placed (no default movie root, no movie quality profile, an adopted movie with no file in a root, or a file outside every root), the upgrade fails and nothing changes. The error names each movie and the fix: start the previous release once, add a profile, then upgrade. A final count refuses the drop if any movie or file is still outside the catalog, so no data is dropped silently. `TestLegacyMovieDropProjectsEveryMovie` and `TestLegacyMovieDropRefusesUnprojectableMovies` cover both engines, and the older upgrade tests seed projectable movies. |

## Unified Download and DownloadTarget (D20, DLD-047)

All downloads move onto one `downloads` row with one or more
`download_targets(item, slot_definition, media_file?)` rows, in stacked steps.

| Step | State | Evidence |
| --- | --- | --- |
| Schema and backfill | Done | The D25 pre-release migration `download_targets` adds `download_targets` (outcome `pending`, `imported`, `not_wanted`, `rejected`, `skipped`, `superseded`; a reason only when rejected; `media_file_id` only when imported; unique `(download_id, item_id, slot_definition_id)`; index `(item_id, slot_definition_id, outcome)`) and `catalog_files.download_id` (MediaFile.download_id, not a foreign key, so a file outlives its download history), on both engines. It backfills one target for every movie Download: the movie item in its ItemSlot's slot, `imported` with the file at the journaled `library_path` when the Download imported, else `pending`. `TestDownloadTargetsMigrationBackfillsMovieDownloads` upgrades a populated database from the previous schema on both engines. |
| TV episode downloads | Done | The D25 pre-release migration `tv_downloads_unified` moves every `tv_downloads` row onto `downloads` (same id, journal, provenance and version; `indexer_id`, `release_size_bytes`, `root_folder_id`, `created_at` and `updated_at` are new nullable columns) with one target in its episode's ItemSlot (`imported` with the journaled library file when it imported, else `pending`), then drops `tv_downloads` on both engines (`TestTVDownloadsUnifiedMigration`). `downloads` is extended in place, not rebuilt: migrations run in one transaction with foreign keys on, so a SQLite rebuild's `DROP TABLE` would cascade into `download_targets`. For the same reason `root_folder_id` is not a foreign key; root removal refuses a root that a journal pins (`TestRootReferencedByJournaledDownload`). The unique `(item_id, release_id)` index becomes plain, because one release may feed several slots of an item. TV store commands (`ClaimTVGrab`, `RecordTVObservation`, `RetryTVImport`, `CompleteTVImport`) work on `downloads` and resolve the slot through the target. One active download per slot, which `active_item_slot_id` enforced, is now the InFlight rule (EVL-061: a pending target of a Download that is not `imported` or `failed`; `import_blocked` counts), checked after the grab locks the slot by bumping its version (EVL-093); `TestClaimTVGrab` races six claims on both engines. A TV import marks its target `imported` with the file and records the Download on the file. |
| Repoint writes (movies) | Done | A movie grab writes its one target in the grab transaction and bumps the ItemSlot version (DLD-008, EVL-093); the import marks every pending target `imported` with the placed file and sets `catalog_files.download_id` (`TestFirstLiveMovieReplay`). |
| Late attach (EVL-091) | Done | `downloadrow.AttachDownloadTargets` attaches slots of the same Title to a Download of the same release that is still `submitting`, `downloading` or `extracting`, under the slot locks (`TestAttachDownloadTargets`). TV episode grabs call it through `Tx.AttachTVGrab`, which also requires the slot to be acquirable and free (`TestAttachTVGrab`); movie grabs call it in `startGrab`. `DownloadItemSlot` returns the first target. Import places one library file per pending target, attached ones included (EVL-090, `internal/app/import_targets.go`). |
| TV season packs (D30) | Partial | The D25 pre-release migration `tv_pack_downloads` moves every `tv_pack_grabs` row onto `downloads` under the same id (its NZBFast marker), mapping `prepared` → `submitting`, `payload_ready` → `importing` and `payload_blocked` → `import_blocked`. The pack's provenance (search job, requester, TitleSlot, season, placement root and path, full-season flag, offer snapshot) moves to `tv_pack_downloads` (one row per Download, cascade). Only gain claims become `pending` targets; claims for episodes that gain nothing are dropped and stay only in the offer snapshot. A finished import's targets come from its journal (`imported` with the recorded file, and `catalog_files.download_id` is set). `tv_pack_placements.grab_id` becomes `download_id`, then both pack tables are dropped, on both engines (`TestTVPackDownloadsMigration`). Pack grabs, observations, retry fences and import completion write through `ChangeDownload` (DLD-043), so the DLD-042 table and the phase hook apply. Packs and episode grabs exclude each other only through the InFlight rule on gain slots, and an episode grab never joins a pack (`NotTVPack` in claim and attach; `TestTVPackGrabExclusionAndRollback`). The DLD-094 fail, remove and ignore actions work on a pack Download and are refused while its import job runs (`TestUserActionsOnTVPackDownload`). The published reservation list is a read view of the Download. A season pack is grabbed interactively from a season recommendation through `POST /api/v1/tv/season-searches/{jobId}/candidates/{candidateId}/grab`, which queues its submission, and the submission worker queues the pack import when it records the settled payload. The TV grab transaction commits a selected Usenet season pack or multi-episode release the same way (`commitTVPackGrab`, `TestTVAutograbCommitsPack`); such a pack has no season search or requester (`20261229430000_tv_pack_automatic` makes that provenance optional), and its workers act under the server's own authority. Pack import refusals map to import codes and go through the reason policy (`Decide`; `TestTVPackImportRefusals`, `TestTVPackImportRefusalFails`), and an imported or failed pack is removed from NZBFast (DLD-104). Packs skip extraction because NZBFast unpacks its own payloads. The web UI grabs a recommended, accepted pack from season search, lists a reservation's episodes that need nothing (`coveredEpisodes`) as covered by the pack, and offers fail, remove and ignore through the download actions (`tv-season-search.spec.ts`, `tv-pack-reservations.spec.ts`). Open: packs still have their own submission and import workers and placement journal. A gain episode covered elsewhere at import time makes the pack stale instead of settling that one target (per-target outcomes). |
| Per-target views (DLD-048) | Done | `GET /api/v1/download-targets` lists one row per target (`view=queue` for non-terminal Downloads, `view=history` for finished ones, filtered by `itemId` and `slotId`, newest first), so a Download feeding two slots is in the queue of each. Each row carries the (item, slot)'s DLD-093 failure count since the user's last acknowledgement and whether it can be redownloaded. `POST /api/v1/download-targets/{id}/redownload` queues a `redownload` search intent for that pair, refusing a target that is not failed or abandoned, already filled, still being fetched by another Download (`not_redownloadable`) or under the recurrence guard (`recurrence_guard`) (`TestDownloadTargetViews`). The web dashboard shows the panel "Queue and history by slot". |
| Repoint reads | Partial | TV season evaluation and movie evaluation read InFlight incumbents from targets: a pending target on a non-terminal download, `import_blocked` included (EVL-061). Imported incumbents match by the target's media file. The TV activity list and job authorization read the slot through the target. Scan, naming preview, seeding recurrence and the grab existence checks read movie downloads through targets. The movie activity list reads the item from the target. Per-target import (EVL-090) is done for movies and TV episodes; season packs keep their own placement journal. Season pack evaluation reads a pack's claims as its pending targets (D30). |
| Remove legacy | Done | D25 pre-release migrations drop `downloads.item_slot_id` (`drop_download_item_slot`) and `downloads.item_id` (`drop_download_item`) on both engines. Before the drop, a Download with no target gets one on its item's first slot (`TestDropDownloadItemMigrationKeepsEveryItem`). A Download's items and slots come only from its targets: `downloadrow.DownloadItemID` resolves the movie of a single-item Download for import, seeding, redownload, blocklist, notifications and the blackhole movie fence. |

## Download phase and retention state machines (DLD-039 to DLD-045)

| Requirement | State | Evidence |
| --- | --- | --- |
| DLD-040 phases | Done | `downloads.phase` takes `submitting`, `submission_unknown`, `downloading`, `duplicate_held`, `extracting`, `processing`, `import_blocked`, `importing`, `imported`, `failed`, `abandoned`. `downloadrow.DownloadTerminalPhases` holds `imported`, `failed` and `abandoned`, and InFlight, backlog, profile evaluation and the seeding sweep use it. The TV download API and web labels carry the new values. Torrent archive extraction writes `extracting`, and the external processing hold writes `processing` (`internal/domain/downloads/download_staging.go`). |
| DLD-041 retention | Done | `downloads.retention` adds `stopped`. `repo.DownloadRetentionAllowed` encodes the DLD-045 moves (`TestDownloadPhaseTable`). |
| DLD-042 transitions | Done | `downloadrow.DownloadPhaseAllowed` is the transition table. A catalog hook on every ent client, including transaction clients, rejects any phase write outside it, single or bulk, with `ErrDownloadTransition`. Rewriting the current phase passes (`TestDownloadPhaseWritesFollowTheTable`, both engines). |
| DLD-043 CAS | Implemented | `downloadrow.ChangeDownload` is the one compare-and-swap write on (id, version, phase): it checks DLD-042 for a phase change, bumps version, sets `failed_at` on failure and returns `ErrDownloadMoved` on a miss; `downloadrow.TransitionDownload` wraps it. Movie and TV observations, add-intent claims, the free-space detail, TV import retry and both transitions to imported go through it; their follow-up jobs are enqueued in the same transaction. Retention-only writes (seeding hand-off, failure retention) run in the transaction of the CAS that preceded them, or CAS on version (seeding manager). The phase hook still rejects any other phase write. |
| DLD-039 vanish | Done | `downloads.absent_polls` and `absent_since` count consecutive complete snapshots that lacked the item. `repo.RecordDownloadAbsence` vanishes the Download after 3 misses spanning 3 minutes, and `repo.ClearDownloadAbsence` resets the count on a sighting. `repo.VanishDownload` moves `submitting`/`downloading` to `abandoned(vanished)` and otherwise sets `retention=vanished`. No blocklist entry or search follows (`TestDownloadVanishRule`, both engines). The client poll (`internal/domain/downloads/download_client_poll.go`) and the seeding manager (`internal/domain/downloads/torrent_seeding.go`) call these with complete snapshots (DLD-020). |

## Edition and Track schema (DOM-107)

Schema only; no code writes or reads these yet. The `edition_track` migration
adds the `editions` and `tracks` tables on both engines without a D25 exception
(`TestEditionTrackMigrationIsExpandOnly`, `TestEditionAndTrackSchema`), plus
`item_slots.target_edition_id` and `edition_locked`,
`catalog_file_links.edition_id`, `track_id`, `part` and `coverage`, and
`catalog_files.part`, `part_count` and `quality_family`. Columns added to
existing tables have no foreign keys, so a future writer must keep the edition
and track references valid and clear them on delete.

Still open for DOM-107: `ItemLink`, `EntityLink` and `ItemRelation`. Follow-ups:
`ExternalID` cannot own an edition or track yet (DOM-027), because widening its
exactly-one-owner check is a constraint change; and the unique
`(file_id, item_slot_id)` index on `catalog_file_links` allows only one track of
an album per file.

## Metadata document cache and TMDb terms (MET-063–MET-068)

The `metadata_docs` migration adds `metadata_docs` and `metadata_refreshes`
on both engines without a D25 exception (`TestMetadataDocsMigrationIsExpandOnly`).
`PutMetadataDoc` sets `hard_expires_at = fetched_at + HardMaxAge` (180 days for
TMDb, none for TVDB). `TouchMetadataDoc` records a 304: it moves `fetched_at`
and moves the terms clock only when the source itself answered (MET-068).
`RefreshTermsDeadline` sets a root's `terms_deadline` to the earliest hard
expiry of its own document and of the documents of its owner's active external
IDs, and pulls `next_due_at` in to `terms_deadline − 7 d` (MET-065, MET-073).
The daily `metadata.tmdb_terms` housekeeper (`internal/platform/housekeeping`) calls
`PurgeExpiredMetadataDocs` with `tmdb.PurgeDocument`: overview, tagline, TMDb
ratings, popularity, certification text and image references are removed;
ids, titles, original titles and dates stay (MET-066, MET-067 default). The
document's hash and validators are cleared so the next fetch is a full one,
`purged_at` is set, and refresh roots past their deadline become due now.
Health issue `metadata.tmdb_terms_purged` reports the count of still-purged
documents and the cause (`source_disabled`, `key_revoked`, `unreachable`); a
full refresh resolves it. `TestTMDbTermsDeadlineAndPurge` covers SQLite and
PostgreSQL.

The refresh planner (`internal/app/metadata_refresh.go`) and
`internal/domain/metadata/refresh` write these tables for TV series (MET-070–MET-077).

Gaps: movies have no planned refresh. No library columns
copy TMDb descriptions (MET-069) and no media-cover cache exists, so the sweep
passes a nil `CoverEvictor`; both must join the sweep when they are added.
