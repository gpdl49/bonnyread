# Import journal

G3 reuses placement, root verification, catalogue writers and River jobs for ARC-044, ARC-048, IMP-041–045 and IMP-071.

## Previous recovery paths

| Path | Crash recovery | Transaction during file work |
| --- | --- | --- |
| Movie | The importing Download stores source, digest and destination. A DownloadTarget stores the retire set. An interrupted copy leaves a private partial. After retirement, old files remain hidden beside themselves. Retry stages again or verifies the final file, completes retirement and records it. Record queues cleanup. | Placement is outside Record. Recycle path preparation was inside Record. |
| Episode | Uses the same evidence as movie imports. Retry verifies publication and repeats subtitle discovery. Startup can block a discarded attempt even if it has an outstanding file effect. | Placement and subtitle discovery are outside Record. |
| Extra targets | Each pending target stores its root and path and shares the Download's fingerprint. Replay verifies publication before settling its outcome in the primary import transaction. | Placement is outside Record. |
| TVPackPlacement | Per-file UUID, source, fingerprint, marker, path and episode slots. `FileID` means recorded and `Cleaned` means the stage link was removed. Retry can recognise a staged or published file and skip recorded work. | Copy preparation was outside the transaction. Publication and marker cleanup were inside it. |
| Rename | A living process can undo moves from an in-memory list after transaction rollback. A crash can leave disk paths ahead of catalogue paths, and a crash after Record can leave empty directories. | Video and extra moves were inside the transaction. |
| Recycle bin | Upgrade cleanup uses a recorded bin destination. The older direct helper moved before its entry committed and could restore only on a returned error. A purge can retry a missing file after interruption. | The direct helper moves inside the caller's transaction. Purge I/O is outside it. |
| Deletion | Library-title file deletion is refused. Upgrade unlinks follow Record. NZBFast removal uses a terminal Download's removal intent and exact client identity. Standalone release jobs could bypass the keep setting. | NZBFast calls are outside Record. |

## Shared journal

Persist one `ImportOp` before the first file change. Its deterministic ID uses a versioned namespace and Download/target or Download/pack ordinal. Manual rename and deletion use an immutable file identity and requested paths. Legacy disk names keep their original effect ID. Plan from collected facts, fixing the fingerprint, root marker, owner, paths, method policy, extras, retire set and follow-up work. Kind adapters supply catalogue checks and the database-only Record callback.

Pack Plan classifies the available payload and checks sample runtimes before writing placements or opening the filesystem journal. Replay and retry check the saved source names against the same title and episode matcher, keep the saved destinations, and check the available payload again. When a source is gone, placement must verify its staged or published evidence.

Keep the existing title, subject and root lock order. Check the current River fence and expected state in each transaction. Private staging runs without the filesystem lock. Take the lock for retirement and publication where supported. Log unsupported locking once and continue. Exclusive names and identity checks protect both copies without the lock. Overlapping attempts can create private stages or repeat an idempotent step. Only the fenced transition selects a stage, publication refuses occupied names, and unlink checks recorded identity. All filesystem effects run between transactions. A witness records device and inode, size and modification time. An unchanged witness needs no content read. A changed witness uses a known digest. A rename starts with metadata alone and can match size and modification time on its own journalled names.

| State | Replay |
| --- | --- |
| `planned` | Verify source and root. Stage under an owned hidden name. Recreate an incomplete copy with its source intact. Flush and verify before advancing. |
| `staged` | Verify stage identity. A transform uses a private reflink or copy. A move may stage a hardlink and defer source unlink. |
| `transformed` | Retire old files and owned extras to known hidden names. Verify each identity and resume partial retirement. A deletion has no replacement to stage. |
| `retired` | Publish without overwriting. Use the inode witness on replay and accept verified size and digest if the inode changed after a remount. |
| `committed` | Verify publication outside the transaction. Record catalogue, coverage, history, outbox and `recorded` together. |
| `recorded` | Verify publication again. Keep the retired file if the publication is missing or changed. Otherwise move retired files to the planned bin or unlink them. Retain seeding sources and completed NZBFast sources when removal is off. |
| `cleaned` | Mark `done` and settle the job. |
| `failed` | Preserve the last import checkpoint so an operator can retry after resolving the conflict. For a permanent pre-Record rename refusal, undo verified changes and retire the failed plan. |

Housekeeping retries unfinished renames. Scans leave the paths owned by an unfinished rename alone. A completed row stays for at least 30 days, and for as long as its Download exists and may need the evidence. Housekeeping prunes eligible rows in bounded transactions.

## Upgrade

Add one migration per backend. Adopt legacy evidence lazily under the same fence, after verifying disk state outside the migration. Preserve Download paths, extra targets, retire sets, pack fingerprints and slot ownership. A pack `FileID` proves Record and its `Cleaned` marker proves cleanup. Pending retire jobs keep their recorded recycle paths. Old renames have no durable row to translate. Preserve existing recycle entries and report ambiguous evidence.

One pull request carries the shared executor, pack integration, rename recovery and operator retry. The SQLite failpoint matrix covers movies and episodes. Smaller process-kill cases cover both database engines.
