# Standard TV pack grab preparation

The season search worker introduced in #112 keeps a private, expiring offer
for each selected managed Newznab season pack or multi-episode result. The
offer commits with the fenced River job completion. It uses the existing
indexer search expiry and cleanup. The season report remains a projection
without release URLs. A completed preview from before this change requires a
fresh search to obtain an offer.

The entry point is `App.prepareTVPackGrab`. Since 2026-12-27 it is reached
through `POST /api/v1/tv/season-searches/{jobId}/candidates/{candidateId}/grab`
(`grabTVSeasonPack`, `library:execute:grab`, idempotent), which takes a
candidate ID from the season recommendation job, prepares the reservation and
queues its submission in the same transaction, and replies `202` with the
reservation view. It takes the completed
season job ID, the job's creation time and the exact managed release ID. The
creation time disambiguates job IDs reused after a logical restore. The
authenticated requester must own the search and have current grab authority
over the TV placement. The transaction reloads assignments, placement, root,
profile, blocklist, indexer, episode mapping, monitoring, air times and
incumbents. The release must still pass with identical covered slots and
gain. Preparation refuses stale offers as a unit. A replay by the authorized
requester returns the existing reservation, including after offer expiry or
cleanup. It does not repeat any side effects.

A pack is a `downloads` row (D30). `tv_pack_downloads` holds its search
provenance, placement and offer, and `download_targets` holds one target per
gain episode. Covered episodes outside the gain are neither targets nor claims;
they stay only in the offer. Both claim paths run under the same catalog writer
lock, using the immediate SQLite transaction or the shared PostgreSQL writer
lock, and refuse a slot that another active Download targets. The Download,
targets and version bumps commit or roll back together. Full logical backups keep the reservation.
Sanitised logical backups remove the private offer and release URL and retain
the reservation and its footprint, consistent with frozen single-episode
download records.

## Private NZBFast worker

The grab route and the automatic grab queue the submission in the transaction
that creates the reservation. `enqueueTVPackSubmission` schedules one active River job per
reservation on a private queue. It checks the requester's current grab
authority. The worker rechecks assignments, managed Newznab URL, placement,
current pack eligibility and exact footprint before fetching and again
before committing the add intent. The reservation's own claims are excluded
from its evaluation. The fetch uses the indexer's current proxy, health,
spacing and grab budget. The worker verifies the NZBFast TV category and
checks the configured free-space reserve against available capacity.

The River attempt, subject fence and reservation version guard the durable
intent and the recorded result. The worker uses the reservation UUID as
the NZBFast marker. An existing marker is reconciled before a fresh add.
Once the intent is committed, retries consult queue and history only,
including after a lost response, missing marker or process exit before
sending the add. A permanently missing marker then leaves the submission
unknown. A held duplicate keeps its separate client ID. Settled history
records Download phase `importing` (`payload_ready` in the reservation view)
and queues the import. The worker retains every
target claim throughout submission and reconciliation.

Full logical restores preserve the intent, marker, client IDs and offer
snapshot. Their River jobs can be recreated through the internal handoff.
An older backup taken before an add intent can recover an existing client
marker while NZBFast retains it. A sanitised restore redacts the release URL,
private offer snapshot, client IDs and submission detail, so the
reservation remains frozen with its footprint. A reservation prepared
before the worker migration lacks the pinned offer snapshot and stays
reserved without a new submission.

## Import

### Missing-file import

`enqueueTVPackImport` accepts a `payload_ready` reservation from its
authorized requester. The private River job has no public job projection.
Since 2026-12-27 the submission worker queues the same job itself, in the
transaction that records the settled payload (`handOffTVPackImport`), so a
pack moves from NZBFast history to import without a manual retry. Before
journaling, the worker
re-observes the exact reservation UUID and client ID in settled NZBFast
history and checks that storage is exactly the UUID directory in the TV
category. It uses the standard-TV planner from #108 to verify the complete
payload footprint. An episode outside the gain still needs matching payload
coverage. A video spanning both gaining and non-gaining episodes is refused.
Until a file is recorded, refusals follow the import reason policy
(`internal/app/tv_pack_import_refusal.go`, DLD-086).

Only slots with empty coverage and no existing catalog file link qualify for
this increment. The worker checks current grab and search authority, the
placement and its monitored episode identities, the release decision and
the destination root marker. It persists the whole plan as
`tv_pack_placements` before writing the library. Each row binds the source
fingerprint, root marker, destination and all episode slots for one file.
Source hashing, copying and replay hashing run outside the catalog writer
lock. Copying writes an attempt-private temporary file in the marked
destination directory. Publication rechecks the fence, reservation, current
authority, journal, root and destination before creating the exclusive links.
The journal link remains as proof of ownership until catalog commit. A file
with the same bytes but without that link is a conflict. The import copies the
source and leaves it in place. After the pack is imported, `client_cleanup`
removes the NZBFast item and its data unless
`BONNYREAD_NZBFAST_REMOVE_COMPLETED=false`.

The River attempt, subject fence and reservation version guard publication,
catalog writes and journal cleanup.
The file, all its episode links, coverage updates and journal progress commit
in one transaction. An interrupted placement can resume from the journal
without fresh client history. If the catalog transaction rolls back after
publication, replay verifies the staged and final paths identify the same
file and records them together. Earlier recorded placements survive later
failures. A full logical restore can re-enqueue with the journal and the
original marked media roots. A sanitised restore retains the journal and
claims and cannot resume the import.

### Private terminal completion

After all placements are cleaned, the import job rechecks the reservation
version and its entire claimed footprint under the catalog writer lock. It
verifies that each journaled file is present in the catalog with the
expected root marker, placement, path, hash and size. Each file must link
to exactly its journaled episode slots, with complete coverage. Together
the files must cover every authorized gain exactly once.

The transition to `imported`, each target's `imported` outcome with its media
file, the slot version bumps, the NZBFast cleanup and River completion commit
together.
The reservation, pinned offer and journal remain for replay. An older
reservation with an already-cleaned journal can finish through the private
handoff without consulting NZBFast. Partial imports, stale attempts,
missing ownership evidence, uncertain submissions and unresolved duplicates
retain their claims. Claims have no time-based expiry.

### Remaining integration

`GET /api/v1/tv/pack-reservations` lists reservations and their currently
held episode claims, which are all gain episodes. Other episodes in the pack
appear only in `coveredEpisodes`. The caller needs TV
activity read access and TV library read access to the reservation's original
root. Scope is reapplied on every page. The response includes catalog IDs,
phase, and an allowlisted recovery reason when applicable. Import reasons
describe journal progress. The response excludes release and indexer
identifiers, credentials, requester and search provenance, downloader IDs,
paths, fingerprints and raw worker details. The read uses the catalog only.

The grab route and the submission-to-import handoff are now wired, and the
TV grab transaction commits selected Usenet packs automatically
(`commitTVPackGrab`). An automatic pack has no search job or requester; its
workers revalidate under the server's own authority, and its indexer may be
enabled for automatic search, RSS or IRC instead of interactive search. Public
enablement still needs compatibility checks for every writer during rolling upgrades. General startup recovery and operator
reconciliation remain open. In particular, a process killed during transfer
may leave an attempt temporary file, and a permanently stale or conflicted
journal needs operator reconciliation.

`POST /api/v1/tv/pack-reservations/{reservationId}/retry` resumes a blocked
pack, and `/api/v1/downloads/{downloadId}/fail`, `remove` and `ignore` end one.
Metadata writers run after import. As of 2026-12-27, packs still lack upgrades
of existing files, sidecars, probe-based sample detection, the file-content
check, download policies, redownload after an automatic pack fails, and the
grab, block and import notification events. Without `file.imported`, media
servers are not refreshed.
