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

## Worker and import handoff

Preparation creates no download, submit job, grab event, or import work.
Keep it internal until the pack worker can claim one durable submission
intent, fence and recover ambiguous client responses, and revalidate the
indexer URL, budget and placement on use. Every writer must understand
pack claims before enabling the feature across a rolling upgrade.

Pack import needs verified coverage for the downloaded files, support for
files shared by several episodes and a journal for all placements.
Non-gaining episodes must be preserved. Before opening the feature, define
cancellation and terminal release of all slot claims, publish the corresponding
events, and test recovery, partial payloads, and full and sanitised restores.
Prepared slots stay reserved until a future workflow explicitly releases
them.
