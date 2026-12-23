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

The logical key is action, movie ID, target, and owner. All first-live jobs run
on the default queue. Pending includes available, scheduled, retryable, and River's explicit
pending state. River v0.51.2 requires running in its uniqueness state list, so
submit and observe include the matching running predecessor's ID in the River
args for a successor. The application checks pending rows by logical key inside
the same SQLite write transaction, including rows from before dedupe was added.

## E1.4 coordination checks

| Area | Checks | Evidence on SQLite and PostgreSQL 15 |
| --- | --- | --- |
| Claims and recovery | `TestPlatformStoreConformance`, `TestSQLiteConformanceHardRestart`, `TestPostgresConformancePeerRescue` | Two claimants compete for one River row. The winning attempt is persisted once. A replacement fences stale completion. SQLite exercises a killed process, and PostgreSQL exercises maintenance and replay on a peer after aging an abandoned attempt. |
| Dedupe | `TestPlatformConcurrentWorkflowDedupe`, `TestPlatformWorkflowFollowUpDedupe`, `TestPlatformWorkflowSelfRescheduling` | Concurrent enqueue returns one scheduled ID and publishes one event. The workflow tests cover pending and applicable running states, legacy rows and successor chains. |
| Leases | `TestLeaseProtocol`, `TestPostgresWatcherLeasesSpreadAndWake` | Competing watcher holders get one live token. Renew, expiry, takeover and stale renew, release and fence checks exercise ownership. PostgreSQL also exercises balancing and notifications. |
| Schedules | `TestPlatformStoreConformance/periodic_schedule`, `TestPlatformIndexerScheduleHandover` | River enqueues one periodic execution. The persisted RSS dispatcher coalesces an overdue schedule, leaves future work alone and advances a due row even when an existing RSS job absorbs the enqueue. PostgreSQL runs successive dispatches on different nodes. |
| Rate limits | `TestIndexerBudgetAcrossConnectionsAndRestart`, `TestPlatformIndexerCooldownAndReservedQuota` | Query and grab budget accounting, slot spacing, RSS quota reservation and cooldown are visible across connections. Query and grab usage persists across reopen. |

The existing `go` and `postgres` jobs in the Check workflow run these tests
with the race detector. The latter provisions PostgreSQL 15. For a local
run, set `BONNYREAD_TEST_POSTGRES_DSN` to a disposable PostgreSQL 15 database
whose user can create schemas. The PostgreSQL cases skip when it is unset.

```sh
go test -race -count=1 ./internal/store ./internal/app ./internal/libraryscan \
  -run 'TestPlatform(Store|Concurrent|Workflow|Indexer)|Test(SQLiteConformanceHardRestart|PostgresConformancePeerRescue|LeaseProtocol|PostgresWatcherLeasesSpreadAndWake|IndexerBudgetAcross)'
```

These checks cover the current River, watcher and indexer implementations.
The generic schedule registry and cron/manual/node-scoped policies
(PLT-046–054) and the shared rate-key API with configurable lane shares
(PLT-126–132) still need implementation and conformance coverage. The indexer
limiter stores spacing and cooldown on SQLite and uses caller-supplied time.
SQLite watcher leases likewise use a node-local clock. River row claims and
attempt fencing guard persisted effects, while jobs for the same subject on
different PostgreSQL workers can overlap before a fenced write (PLT-033).
