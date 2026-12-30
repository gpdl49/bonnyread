# Import journal

G3 covers the mutation paths in ARC-044, ARC-048 and IMP-041–045, with the private-copy guard in IMP-071. Keep the existing placement, root verification, catalogue writers and River jobs.

## Current recovery

| Path | Durable evidence and crash behaviour | Transaction during file work |
| --- | --- | --- |
| Movie | An importing Download has source, digest and destination. A DownloadTarget can hold the retire set. Interruption during copy leaves an attempt-specific partial. After retirement the old file is hidden beside itself. Retry stages again or accepts an already published digest and finishes retirement. Record settles the catalogue and queues source and retirement cleanup atomically. | Primary placement is outside Record. Inspect cleanup separately from Record. |
| Episode | Uses the same source, destination and retirement evidence. Retry verifies the published file and repeats subtitle discovery before Record. The TV recovery job can block a discarded attempt, even when it has disk effects still to settle. | Placement and subtitle discovery are outside Record. |
| Extra targets | Each pending target journals its root and destination. It uses the Download's fingerprint with a target-specific effect ID. A retry after publication verifies and reuses it. Outcomes are recorded with the primary import. | Placement is outside Record. Covered slots are refused. |
| TVPackPlacement | A UUID row holds one file's source, fingerprint, root marker, path and episode slots. `FileID` marks Record, `Cleaned` marks marker removal. Retry can reuse stage/publication evidence before Record, skip recorded placements, and retry marker cleanup. Sources are retained by placement itself. | Stage preparation is outside the transaction. `Record` checks destination and publishes inside `Transact`. `Apply(clean=true)` opens the root and cleans the marker inside it. |
| Renames | Manual apply keeps an in-memory undo list. A failed transaction in a living process can undo its moves. Process death after a move and before commit can leave some files at new paths while the catalogue still points at old paths. After commit only empty parent cleanup remains. | The catalogue transaction stays open during the video and extra moves. |
| Recycle bin | Upgrade Clean uses the recorded recycle entry and a deterministic destination. The older direct retire helper moves before its entry commits and can only restore on a returned error. Purge removes first and records second; interrupted purge can repeat the missing-file check. | The direct retire helper moves under the caller's transaction. Purge file work is outside Record. |
| Deliberate deletion | Library-title removal with file deletion is refused today. Upgrade deletion without a bin is a post-Record hidden-file unlink. NZBFast removal uses the terminal Download's removal intent; retry observes or repeats removal by exact client identity. Single import source-release jobs can run independently of the NZBFast keep setting. | NZBFast observe/remove is outside the recording transaction. |

## Shared executor

Persist one `ImportOp` per placement or mutation group. Derive its ID from a versioned namespace and stable owner keys (Download and target, or Download and pack ordinal). Rename/delete use the mutation kind and immutable file identity with its old and requested new paths. Keep a legacy effect ID separately where older disk names depend on it. Plan from collected facts, then save the plan before staging. It fixes source fingerprint, root ID and marker, relative paths, slot owners, method policy, extras, retire set, transforms, retention and follow-up work. Use catalogue predicates to check the snapshot still applies. Kind adapters supply those predicates and the database-only Record callback.

Use the existing title, subject and root lock order. Use a filesystem lock across effects where supported and log unsupported locking once. Correctness also holds without it. Each attempt can create its own hidden stage, but only the fenced database transition can select one. Retirement and publication never replace an occupied path. Before unlinking, verify the path against its recorded identity. Overlap can leave an unselected hidden stage or repeat an idempotent step. Recheck the River fence and expected state in each journal transaction. The current fenced attempt or its recovery successor may advance an op. All filesystem reads and writes happen between transactions. A path owned by another op or an unexpected inode stops progress without guessing which copy to delete.

| State persisted | Recovery after interruption |
| --- | --- |
| `planned` | Verify root and source. Stage under an op-owned hidden name. An incomplete copy can be recreated with the original intact. Flush and verify before advancing. |
| `staged` | Verify stage identity. If a transform is requested, use a private reflink or copy and verify its output before advancing. The executor owns the private-copy requirement for every transform. A move can stage using a hardlink and defer source unlink. |
| `transformed` | Retire the planned files and extras to known hidden names beside the originals. Verify each identity and resume partial retirement. A deletion has no input to stage. |
| `retired` | Publish without replacing an unrelated destination. Keep a publication witness through Record. If the inode differs after a remount, a matching size and saved digest also prove the content. |
| `committed` | Verify the published evidence outside the transaction. Atomically write catalogue, coverage, history/outbox, cleanup intent and `recorded`. |
| `recorded` | Verify that the published file still protects the payload. If it is missing or differs, preserve the retired copy and report the conflict. Otherwise move retired files into the planned bin or unlink them. Clean op-owned temporary names. Keep seeding sources and completed NZBFast sources when removal is off. |
| `cleaned` | Mark `done` and settle the job. A retry performs no file work. |

Retry from the last committed state. A permanent failure before Record uses verified evidence to undo publication and restore retired files without overwriting an occupied path. Persist `failed` with compensation pending until that work completes. Once Record commits, failures resume cleanup and preserve the recorded file. Startup recovery and reclaimed jobs use the same entry point and record a visible refusal on the Download for ambiguous paths. The existing import retry resumes the same plan after the user resolves the conflict.

## Upgrade and delivery

Add the journal with one migration per backend. Import legacy rows lazily under the same fence, including startup recovery for abandoned jobs. Copy the saved paths, retire set, fingerprints and ownership into the plan. Distinguish stage, retire and publish using the old names and verified evidence outside the migration transaction. Only infer publication when legacy evidence identifies the file. Translate a recorded target or pack `FileID` to `recorded`, and a pack's `Cleaned` marker to `cleaned`. Resume pending legacy retire jobs from their recorded recycle paths. Old renames have no durable row to translate. Preserve existing recycle entries and surface inconsistent paths for inspection.

Ship single movies and episodes first, then packs after V7, then the rename and deletion paths in use. Extend the process-kill fixtures with parallel cases for each state and transfer method, with and without retirement, on SQLite and PostgreSQL. Check legacy evidence at upgrade and assert that filesystem callbacks run outside transactions.
