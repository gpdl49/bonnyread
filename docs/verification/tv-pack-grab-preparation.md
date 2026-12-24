# Standard TV pack grab preparation

The season search worker introduced in #112 keeps a private, expiring offer
for each selected managed Newznab season pack or multi-episode result. The
offer commits with the fenced River job completion. It uses the existing
indexer search expiry and cleanup. The season report remains a projection
without release URLs. A completed preview from before this change requires a
fresh search to obtain an offer.

The internal entry point is `App.prepareTVPackGrab`. It takes the completed
season job ID, the job's creation time and the exact managed release ID. The
creation time disambiguates job IDs reused after a logical restore. The
authenticated requester must own the search and have current grab authority
over the TV placement. The transaction reloads assignments, placement, root,
profile, blocklist, indexer, episode mapping, monitoring, air times and
incumbents. The release must still pass with identical covered slots and
gain. Preparation refuses stale offers as a unit. A replay by the authorized
requester returns the existing reservation, including after offer expiry or
cleanup. It does not repeat any side effects.

`tv_pack_grabs` holds the release, search provenance and placement.
`tv_pack_grab_targets` reserves every covered ItemSlot and identifies which
ones yield gain. A slot outside gain still excludes a single or pack grab.
Both claim paths run under the same catalog writer lock, using the immediate
SQLite transaction or the shared PostgreSQL writer lock. The target index
also enforces pack-to-pack uniqueness. The header, targets and version bumps
commit or roll back together. Full logical backups keep the reservation.
Sanitised logical backups remove the private offer and release URL and retain
the reservation and its footprint, consistent with frozen single-episode
download records.

## Private NZBFast worker

Preparation still creates only the reservation. The internal
`enqueueTVPackSubmission` handoff schedules one active River job per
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
records `payload_ready` for a later workflow. The worker retains every
target claim throughout submission and reconciliation.

Full logical restores preserve the intent, marker, client IDs and offer
snapshot. Their River jobs can be recreated through the internal handoff.
An older backup taken before an add intent can recover an existing client
marker while NZBFast retains it. A sanitised restore redacts the release URL,
private offer snapshot, client IDs and submission detail, so the
reservation remains frozen with its footprint. A reservation prepared
before the worker migration lacks the pinned offer snapshot and stays
reserved without a new submission.

## Import and enablement handoff

Pack import needs verified coverage for the downloaded files, support for
files shared by several episodes and a journal for all placements.
Non-gaining episodes must be preserved. Before opening the feature, every
writer in a rolling upgrade must understand pack claims. Define
cancellation and terminal release of all slot claims, publish corresponding
events, and test partial payloads and import recovery. Prepared slots stay
reserved until a future workflow explicitly releases them.
