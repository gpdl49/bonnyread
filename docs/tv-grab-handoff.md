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

Reading any of these jobs requires the slot's grab permission. `resource.changed`
events with the resource `tv_download` follow the scope of the download list.
