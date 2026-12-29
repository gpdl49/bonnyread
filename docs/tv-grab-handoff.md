# TV grab workflow

`POST /api/v1/tv/searches/{searchId}/results/{resultId}/grab` starts the
download of one TV episode, from Usenet or a torrent. Automatic grabs commit
through `commitTVGrab` with the same jobs. Season packs use their own workers;
see [TV pack grabs](verification/tv-pack-grab-preparation.md). The endpoint requires `library:execute:grab` on the
episode slot's current root groups. `GET /api/v1/tv/downloads` lists downloads
under the media-kind scope of `activity:read`.

The grab transaction authorizes the slot before it looks up the idempotency
key. A new grab revalidates the stored release against the current episode, TV
profile, blocklist, library root and managed indexer origin. If a download of
the same release for the series is still being fetched, the episode joins it as
a target (EVL-091). Otherwise it calls `ClaimTVGrab` or `ClaimTVTorrentGrab`. The download, its event, the job and the idempotency response
commit together. Repeating an active selection returns the original job.

## Jobs

These jobs have the River kind `first_live`. `tv_submit` and `tv_observe` run in
the queue `tv`; `tv_import` runs in `io` and holds the series' title key
(IMP-093). Older nodes know the kind but do not work these queues, so they never
claim a TV action. The job arguments hold no NZB URL, credentials, paths or
journal data; a torrent job adds `torrentTarget`:

```json
{
  "action": "tv_submit",
  "itemId": 0,
  "target": "<TV download UUID>",
  "owner": "<configured owner name>",
  "requester": "<authenticated user ID>"
}
```

| Action | Work | Follow-up |
| --- | --- | --- |
| `tv_submit` | Verify the client, fetch the NZB or torrent, check its file list, commit the add intent, add once | `tv_observe`, or `tv_submit` if nothing was added |
| `tv_observe` | Find the download by its marker, settle extraction and any processing hold, and journal a finished payload | `tv_observe`, `extract` or `tv_import` |
| `tv_import` | Check for a sample, compare with existing files, place the journaled file and record it, for each target | `tv_release_source`, `tv_write_metadata`, `retire_clean`, and `client_cleanup` or seeding, as needed |

All three claim the fence `tv_download:<UUID>`; a job snoozes while another
running job holds it. Each follow-up commits with the
state change and the completion of its predecessor. After the add intent
commits, a lost response or a restart leads only to observation.

`tv_import` checks the root's marker, conflicting library and catalog paths and
free space, then uses the same journaled placement as movies. It accepts only
the TV root reserved at startup, which the root folder API cannot change, so
root folder requests do not wait for a TV copy. An unavailable
root or low space snoozes the job for up to a day. `CompleteTVImport` writes the
file, its link and the slot's coverage in the transaction that completes the
job. Every action cancels a row that was restored without its release URL
before it contacts a service or opens a root.

A payload that is gone or no longer matches the journal blocks the import as
`payload_missing` or `payload_changed`. Refusals with an import code follow the
import reason policy (DLD-086): block, fail, not wanted or retry. Other failures
retry. If River discards
the job, the periodic `tv_import_recovery` job blocks the download as
`import_retries_exhausted`. A block keeps the journal and the slot.

## Retry a blocked import

`POST /api/v1/tv/downloads/{downloadId}/retry-import` with `{"version": n}` and
an `Idempotency-Key` queues `tv_import` again under the same journal. It requires
`library:execute:import` on the episode's current root groups and, if the series
has moved, also on the journaled root's groups. That is checked before the
idempotency key.

The download must be `import_blocked` or `importing` with a journal and without
a waiting or running `tv_import` job of any owner. A stale version returns 412.
Restored rows, removed episodes and episodes that already have a file return
409. The retry contacts neither the indexer nor NZBFast. The worker repeats
every check, so a conflict that remains blocks the download again and the
existing file stays.

## Access and events

Reading any of these jobs requires the slot's grab permission; the import
permission also suffices for `tv_import`, `tv_release_source` and
`tv_write_metadata`. `resource.changed`
events with the resource `tv_download` follow the scope of the download list.

## Health

Two checks run while the catalog holds the reserved TV root `tv-library`. They
report nothing when TV was never configured. Clearing `BONNYREAD_TV_LIBRARY_DIR`
does not remove the root, so the checks continue. Issues appear in
`GET /api/v1/health` and as `health.failed` and `health.restored` events.

| Check | Code | Subject | Condition |
| --- | --- | --- | --- |
| `tv_root` (node, 5 min) | `platform.root_unavailable` | `root_folder:tv-library` | `reason` is `missing_marker`, `marker_mismatch`, `marker_unreadable`, `root_unavailable` or `root_not_writable` |
| `tv_download_client` (cluster, 2 min) | `downloads.tv_client_settings` | `nzbfast:bonnyread-tv` | The instance settings or the `bonnyread-tv` category would block a TV submission |
| `tv_download_client` | `downloads.client_unreachable` | `nzbfast:bonnyread-tv` | NZBFast does not answer or has another version |

These issues hold no path, marker value, origin, key or upstream error text. The
existing `roots` check also covers the TV root and does include its path.
The `download_client` check still verifies only the movie category. An outage
or an instance-wide setting that blocks both kinds raises an issue in each check.
An issue resolves on the first run after the repair.

Neither check affects `/livez` or `/readyz` (DEP-012, PLT-095). A registered TV
root that is unavailable at startup does not stop Bonnyread: `tv_root` reports
it and TV writes wait. First setup and a mismatched path still fail with
`configure TV library`. See [TV root startup](design/tv-root-startup.md).
