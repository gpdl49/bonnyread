# TV grab workflow

`POST /api/v1/tv/searches/{searchId}/results/{resultId}/grab` starts the
download of one standard TV episode. It requires `library:execute:grab` on the
episode slot's current root groups. `GET /api/v1/tv/downloads` lists downloads
under the media-kind scope of `activity:read`.

The grab transaction authorizes the slot before it looks up the idempotency
key. A new grab revalidates the stored release against the current episode, TV
profile, blocklist, library root and managed Newznab origin, then calls
`ClaimTVGrab`. The download, its event, the job and the idempotency response
commit together. Repeating an active selection returns the original job.

## Jobs

Every TV job has the River kind `first_live` and the queue `tv`. Older nodes
know the kind but do not work the queue, so they never claim a TV action. The
job arguments hold no NZB URL, credentials, paths or journal data:

```json
{
  "action": "tv_submit",
  "movieId": 0,
  "target": "<TV download UUID>",
  "owner": "<configured owner name>",
  "requester": "<authenticated user ID>"
}
```

| Action | Work | Follow-up |
| --- | --- | --- |
| `tv_submit` | Verify NZBFast, fetch the NZB, commit the add intent, add once | `tv_observe`, or `tv_submit` if nothing was added |
| `tv_observe` | Find the download by its marker and journal a finished payload | `tv_observe` or `tv_import` |
| `tv_import` | Place the journaled file and record it | none |

All three claim the fence `tv_download:<UUID>`. Each follow-up commits with the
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
`payload_missing` or `payload_changed`. Other failures retry. If River discards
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
permission also suffices for `tv_import`. `resource.changed`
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

Neither check affects `/livez` or `/readyz` (DEP-012, PLT-095). Startup is
separate and unchanged: with `BONNYREAD_TV_LIBRARY_DIR` set, Bonnyread refuses
to start if the TV root is inaccessible or its marker is missing or foreign. A
restart in that state fails with `configure TV library` in the process error,
not with a health issue.
