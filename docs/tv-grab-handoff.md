# TV grab worker handoff

`GET /api/v1/tv/downloads` is registered in the production router and uses the
existing media-kind scope for `activity:read`. The staged grab route,
`POST /api/v1/tv/searches/{searchId}/results/{resultId}/grab`, requires
`library:execute:grab` on the episode slot's current root groups. The production
OpenAPI overlay still removes that path.

The grab transaction authorizes the slot before looking up its idempotency key.
A new grab revalidates the accepted stored release against the current episode,
TV profile, blocklist, library root and the managed Newznab origin, then calls
`ClaimTVGrab`. It commits the download, the job insertion and the idempotency
response together. Repeating an active selection can return the original job.
The returned job targets the TV download with `target.type = "tv_download"`.
Reading that job through `GET /api/v1/jobs/{jobId}` also requires the TV slot's
grab permission.

The River job uses kind `first_live` and the existing `workArgs` fields:

```json
{
  "action": "tv_submit",
  "movieId": 0,
  "target": "<TV download UUID>",
  "owner": "<configured owner name>",
  "requester": "<authenticated user ID>"
}
```

Register `tv_submit` in the worker with a TV download fence keyed by `target`.
Resolve the download and indexer from the catalog. Use `CheckTVDownloadResumable`
and the current managed Newznab client to verify provenance and fetch the NZB.
The worker supplies current credentials, so the stored NZB URL contains only the
credential-free link. Commit `ClaimTVAddIntent` before Add. Use the download UUID
as the downstream marker and route an existing intent or ambiguous Add outcome
through Observe. The job arguments carry no NZB URL, credentials, storage paths
or journal data.

Once the Add/Observe path is wired and verified, remove the grab action from
`internal/httpapi/gen/live-routes.overlay.yaml`, regenerate the production
bindings, and switch the grab method's request and response types from
`gen/tvacquisition` to `gen`. Add the grab operation to the live TV route
allowlist and exercise it through the real handler.
