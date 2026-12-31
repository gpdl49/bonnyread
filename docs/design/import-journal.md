# Import journal

G3 reuses placement, root verification, catalogue writers and River jobs for ARC-044, ARC-048, IMP-041–045 and IMP-071.

Movie, episode, extra-target and Usenet pack placements share the journal. Manual and metadata-triggered renames also use it. Library-title and individual-file deletion use journalled retirement (`TestImportListAPI`, `TestDeletionRecoversEachCheckpoint`). Upgrade retirement and NZBFast source cleanup verify the recorded destinations before removing files.

## Shared journal

Persist one `ImportOp` before the first file change. Its deterministic ID uses a versioned namespace and Download/target or Download/pack ordinal. Rename and retirement use an immutable file identity and requested paths. Legacy disk names keep their original effect ID. Plan from collected facts, fixing the fingerprint, root marker, owner, paths, method policy, extras, retire set and follow-up work. Kind adapters supply catalogue checks and the database-only Record callback.

Pack Plan classifies the available payload and checks sample runtimes before writing placements or opening the filesystem journal. It snapshots eligible episode gains and their retire sets. A late non-gain or unsafe shared file records a typed target rejection and leaves the incumbent intact. A partial import retains NZBFast data (`TestTVPackKeepsNonGainFiles`). `TestTVPackUndoRestoresIncumbent` and `TestPackUpgradeJournalProcessReplay` cover rollback and crash recovery for replacement files. Replay and retry check the saved source names against the same title and episode matcher, keep the saved destinations, and check the available payload again. When a source is gone, placement must verify its staged or published evidence.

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

Metadata-triggered rename shares the title mutation lock with import. It defers files that are themselves seeding and keeps a title folder that contains unknown files. The Record outbox publishes `file.renamed` with both paths so video-server refresh can cover the old and new locations. See `TestAutomaticMetadataRename` and `TestAutomaticRenameRefreshRollbackAndConflict`. Housekeeping retries unfinished renames. Scans leave the paths owned by an unfinished rename alone. A completed row stays for at least 30 days, and for as long as its Download exists and may need the evidence. Housekeeping prunes eligible rows in bounded transactions.

## Upgrade

Migrations on both databases add the shared journal. Replay adopts legacy evidence lazily under the same fence, after verifying disk state outside the migration. Preserve Download paths, extra targets, retire sets, pack fingerprints and slot ownership. A pack `FileID` proves Record and its `Cleaned` marker proves cleanup. Pending retire jobs keep their recorded recycle paths. Old renames have no durable row to translate. Preserve existing recycle entries and report ambiguous evidence.

`TestImportJournalCheckpointMatrix` covers movie and episode failpoints on SQLite. `TestEpisodeAndPackJournalProcessReplay` exercises smaller process-kill cases with both database fixtures. `TestTVPackImportLeavesCatalogWritable` covers pack I/O outside the catalogue transaction. Live NFS and SMB mounts remain unverified.
