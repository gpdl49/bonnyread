# Bonnyread browser app

Use Node 24 LTS. Run these commands from `web/`.

```sh
npm ci
npm run check
npm run build
```

The generated types come from the API contract source, `../api/openapi/first-live.yaml`.
Update it and run `npm run generate` when that contract changes. The check rejects
generated types that are out of sync.

## Go embedding

Embed `build/`. Before serving `build/index.html`, replace every occurrence of the literal
`/__BONNYREAD_BASE_PATH__` in that HTML with the normalized mount path, for example
`/bonnyread`. Use the empty string for a root mount. Validate the configured prefix as a
same-origin URL path safe for literal insertion into both HTML attributes and JavaScript
strings. Use a leading slash for non-root prefixes and omit their trailing slash. Redirect
the bare prefix to the mounted root with a trailing slash. Serve `build/_app/` under the
same prefix and retain the inline SvelteKit bootstrap in the shell.

Mount `/api/v1/` under that prefix as well. SvelteKit reads its runtime base from the shell.
Both the API client and EventSource use it with same-origin cookies. Serve the shell and
assets without rewriting the hashed bundles. `npm run dev` runs at the root and expects
the API on that origin.

## Browser end-to-end tests

`npm run test:e2e` (or `../scripts/check-web-e2e` from the repository root) runs the
Playwright suite in `e2e/` against the real Go binary and synthetic providers. See the
repository README's "Browser tests" section.

## Browser smoke

After building, run `npx playwright install --with-deps --only-shell chromium` once (or
`npx playwright-core install chromium` on a host that already has Chromium's system libraries)
and then run `npm run smoke`. Set `CHROMIUM_EXECUTABLE` to use an installed Chromium binary.
The `web` CI job runs the smoke after `npm run build`, using the headless shell pinned by
`playwright-core` in `package-lock.json`. The smoke serves the built SPA and a synthetic API over loopback at both
root and a nested prefix.

It signs in as an Owner on a desktop viewport under the nested prefix, then as a Member and
as an Owner on a 390 px phone viewport at the root, with principals that carry the built-in
role grants. The phone runs fail if the page scrolls horizontally. The Owner phone run also
runs axe with the e2e suite's WCAG tags over every admin panel. Each run
checks the boot reads: health, the principal (`auth/me`), API keys and every panel the
principal can see. The fixtures are synthetic and shaped to the contract. The smoke fails
on any request it does not expect, any read the principal's permissions should hide, any
request that leaves the loopback origin, and any page error. A panel that reads when the
dashboard loads needs a fixture in `dashboardReads` in `scripts/smoke.mjs`. Otherwise it
must read only when opened.

The activity feed shows import phase and reason codes from the API. The deployment
contract exposes job lookup by ID, so the Jobs panel tracks grab and reindex responses,
and accepts an ID for other jobs. The recent search and tracked jobs are retained in the
current browser tab.

## Requests

`src/lib/requests/` holds the request workflow for TV seasons, TV series and movies. Its types come from
`src/lib/schema.d.ts`, which `npm run generate` writes from the one API contract
`../api/openapi/first-live.yaml` (published as `../api/openapi.yaml`); the check rejects stale
types. The UI reads the live
`/api/v1/openapi.json` and shows a control only when the server advertises its operation and the
principal holds the permission, so a server without the operations shows no request controls and
receives no request calls.

The requests page also offers TV discovery to principals with `discover:read` and
`request:create` for TV, including Requesters without `library:read`: a TMDb search, then the
catalog handoff for one match in the request slot. Only a `requestable` answer opens the
request form; an absent series and one outside the principal's request scope both read
`not_in_catalog`, and the UI does not tell them apart.

The request form's "Search when fulfilled" choice sends `searchOnFulfil`. It starts off, and
resets to off after each submitted request. When it is on, fulfilment (at auto-approval, approval
or a later fulfilment job) queues one exact search per regular episode in scope that has aired and
is not yet complete in the slot; specials and unaired episodes are skipped. Results are stored for
review and nothing is grabbed automatically. The request list marks requests that carry the choice.

Principals whose role grants `request:approve` for TV (Owner, Admin, Manager) also get a review
queue on the same page: other requesters' pending requests, with Approve and Decline (an optional
reason, at most 512 characters, which the requester sees), and approved requests whose fulfilment
stopped, with Retry. Each decision reads the request's ETag, sends it in `If-Match` and keeps its
`Idempotency-Key` until the server answers for good, so a lost response replays. A stale version
(412) or illegal transition (409) re-reads the request and shows its current state; a request outside
the approver's library groups is not listed and reads as absent. Requester names are shown as user
IDs, because approvers may lack `user:read`.

A Request policy panel on the same page administers quotas and slot rights (IAM-068, IAM-069,
IAM-080, IAM-081). Principals with `user:read` across every library group for a kind (Owner,
Admin) read the TV and movie quota defaults for the global fallback and each built-in role, and one
user's override; with `user:update` they replace a setting or restore inheritance. Only an Owner
can change the Owner default or an Owner's override. Principals with `library:read` across every
library group for TV read the `tv-hd` slot's effective and configured request rights; with
`library:update` (Manager and up) they choose roles for each list or return it to the built-in
roles. These writes carry no version: a refused write (403, 404 when the target is outside the
principal's scope, 409 when two role defaults would have no single most generous window, 422)
shows the server's reason and re-reads the setting. The quota sections cover TV and movies only,
the P1 kinds with requests.

`e2e/requests.spec.ts` checks against the real binary that every request operation is advertised,
that controls follow the principal's permissions and that the server refuses the rest, and drives
the request UI through states the server cannot reach quickly with a contract-shaped fake
(`e2e/support/fake-requests.ts`). `e2e/request-discovery.spec.ts`, `e2e/request-approval.spec.ts`,
`e2e/request-policy.spec.ts` and `e2e/request-search.spec.ts` drive the real adapter
(`internal/api/requestadapter`) in the same binary. The request forms offer the slots that
`GET /api/v1/users/me/request-slots/{kind}` lists for the caller.
