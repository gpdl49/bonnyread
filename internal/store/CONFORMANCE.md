# SQLite platform conformance

These file-backed tests exercise Bonnyread's single-writer deployment with River
and riversqlite v0.51.2 and modernc.org/sqlite v1.64.0. They use disposable state
directories and synthetic jobs.

| Test | Requirements | Evidence |
| --- | --- | --- |
| `TestSQLiteConformanceSchemaVersions` | PLT-001, PLT-027, PLT-112, D22 | The embedded Atlas version list matches the applied catalog ledger used in backup manifests. |
| `TestSQLiteConformanceTransaction` | PLT-027–028, PLT-037, PLT-063, PLT-066–067, D22 | River claims the committed enqueue. Aborted enqueue leaves no catalog, queue, or event rows. Failure at River completion rolls back the domain update, follow-up and event. A successful retry commits all of them and the completion. |
| `TestSQLiteConformancePendingDedupe` | PLT-030, D22 | River reuses the matching scheduled row in an application transaction. Rollback releases its uniqueness key. A distinct target is admitted. |
| `TestSQLiteConformanceWorkflowFollowUpDedupe`, `TestSQLiteConformanceSelfRescheduling` | PLT-030, D22 | Duplicate available, scheduled, retryable and applicable running jobs reuse their IDs without publishing another queued event. A legacy pending job without a River uniqueness key also dedupes. Submit and observe each complete a three-job chain with one successor per attempt. |
| `TestSQLiteConformanceSubjectSerialization`, `TestSQLiteConformanceSubjectFence` | PLT-033, PLT-035–037, D22 | The single worker slot holds another job for the subject pending. An older generation cannot complete even if its River row still says running. |
| `TestSQLiteConformanceCancellationFence`, `TestSQLiteConformanceWorkerTimeout` | PLT-037, PLT-040–041, D22 | A committed River cancellation request closes the fence before worker notification. A worker with an expired River context cannot commit. |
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

## Remaining RDM-007 E1.4 coverage

Bonnyread's leases (PLT-055–061), schedules (PLT-046–054), and rate limiter
(PLT-126–132) await implementation and conformance tests. PostgreSQL 15
conformance with at least two nodes is separate work.
