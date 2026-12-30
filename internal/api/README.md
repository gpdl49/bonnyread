# HTTP API

Mount `New(backend, publicOrigin)` at `/livez`, `/readyz`, `/metrics`, `/metrics/cluster` and `/api/v1/` on the outer mux. Keep the original URL path when forwarding. Set `publicOrigin` to the browser-facing scheme and authority, including any nondefault port. HTTPS origins produce Secure session cookies. The handler serves the embedded contract at authenticated `GET /api/v1/openapi.json`.

Run `go generate ./internal/api/gen` to bind the contract `api/openapi/first-live.yaml`, and `./scripts/check-api --write` to bundle it into the published `api/openapi.yaml`. The directive pins oapi-codegen v2.9.0. The generator preserves source operation ID casing in the embedded spec. Kin validates requests against that spec using the same matched path values as the generated strict handlers.

- Login, session validity, readiness, workflow state, and event storage come from `Backend`. Return a typed `*Problem` with a client-safe detail for expected errors. For invalid login credentials return a typed 401. Other errors receive a generic 500, or 503 from readiness. `Execute` returns the contract's success status and serialized JSON, plus a `Location` on job acceptance. The raw representation is preserved across idempotent replies.
- A keyed request passes the idempotency key and a SHA-256 fingerprint of the operation ID, HTTP method, canonical route path with bound parameters, and normalized JSON body. The fingerprint is independent of the key, session, and process. The backend owns durable key scope, conflict and replay decisions, and atomicity.
- `POST /api/v1/auth/logout` requires the session cookie and the same-origin check. It calls `Backend.Logout` with that cookie, which must revoke only that session and treat an unknown one as already revoked. It then closes the session's event streams on this process and expires the cookie with the attributes Login set. Streams on other processes end at their next heartbeat check. The answer is 204, or 200 with `endSessionUrl` when an OIDC provider that advertises `end_session_endpoint` issued the session (IAM-038).
- Login throttling belongs to the backend (IAM-058, `internal/app/auth_throttle.go`). Its counters are database rows, so nodes share them and they survive restarts. This package supplies the client address, which it takes from forwarding headers only when the peer is in `BONNYREAD_TRUSTED_PROXIES`.
- SSE starts at the current tail when no cursor is supplied. A cursor older than the replay window or ahead of the tail receives a reset with the current tail ID. The immediately preceding ID can replay the oldest retained event. Supply ordered, positive event IDs from `EventsAfter`, and use zero bounds for an empty log. Comma-separated `topics` matches `Event.Topic` exactly. The backend owns retention, and each event carries the permission a principal needs to see it. The transport sends new events when the backend signals a change, polls every 500 ms as a fallback, and sends ephemeral progress events without an ID. It rechecks session validity at each 15-second heartbeat, and caps connections at four per session and 64 per process. Proxy buffering and timeouts, principal-wide limits, and server-shutdown draining belong to the outer server or a later integration.
- Every contract operation is authorised from its `x-permission` after authentication by the single route authoriser in `auth.go` (IAM-007, IAM-060, API-031). The backend resolves the session or API key to a `Principal`, and `Principal.Can` checks the permission, with an API key's cap applied (IAM-054). Handlers never check permissions. `public` operations skip it, and startup fails if an operation lacks `x-permission`, or if a `public` operation does not declare `security: []`.
- Scoped resources (`library`, `request`, `issue`, `discover`, `activity`; IAM-062) are checked twice. The route authoriser admits a principal that holds the permission in any of its role assignments. The backend then calls `Authorize(principal, permission, target)` for one row, which returns 404 `not_found` for a row outside every assignment's scope and 403 `forbidden` for a row the principal can read but not act on, or `ScopeFilter(principal, permission)` for a list, so lists and their cursors contain only rows in scope (IAM-060, IAM-063, IAM-064). A backend implementing `EventScope` hides events about out-of-scope rows from event streams. Library groups and role assignments are served by `ScopeBackend`.
- `GET /metrics` and `GET /metrics/cluster` are contract operations with `x-permission: metrics:read` (PLT-099). They run through the same validation, authentication, authorisation and request metrics as the rest of the API, and return the Prometheus text format 0.0.4. `/metrics` serves `metrics.Default` (Go runtime, process and HTTP metrics). `/metrics/cluster` serves the backend's `ClusterMetricsBackend` gauges. Label values and help text pass through `metrics.Secrets` before encoding (PLT-125).
- HTTP request metrics use the OpenAPI route template (for example `/api/v1/searches/{searchId}/results`) as the `route` label, never the raw path. Requests that match no operation are not recorded.
- `GET /api/v1/health` uses the backend's `HealthBackend`. The `health.failed` and `health.restored` events stream on the `health` topic.
- The outer mux owns request guards and RFC 9457 responses for routes it serves directly. Disable URL query logging at that layer if it could capture credentials before the API rejects them.
- PCD profile entities (`/api/v1/profile-entities/{entityId}`, 07-profiles PRF-107) use `ProfileEntityBackend`. `GET` (`profile:read`) returns the effective document, per-path provenance and stored patches, with the entity revision as the ETag. `PUT` (edit), `POST …/reset` and `POST …/conflicts/resolve` (`profile:update`) and `DELETE` require `If-Match` with that revision. They write the local layer, or the draft layer with `layer=draft` (which needs `profile:execute:publish`). Each runs in one transaction with the database lock (PRF-104) and its audit event (`profile_entity.edited`, `profile_entity.reset`, `profile_entity.conflicts_resolved`), so a failed audit insert rolls the patches back. Errors are 412 `precondition_failed` (stale or malformed `If-Match`), 422 `invalid_profile_entity` (per-path `errors`), 409 `conflict_not_pending` and 409 `profile_entity_unsupported` (an entity that upstream removed, or a write the entity or its database does not allow). Reads are not audited (IAM-091); denials are, by the route authoriser. Drafts and publishing have their own routes under `/api/v1/profile-databases/{databaseId}` (`drafts`, `drafts/discard`, `publish`). Entities are materialised into the effective profile rows that evaluation reads. Not served yet: per-aggregate routes and clone.
- PCD listings use `ProfileListingBackend` (`profile:read`; the `profile` resource is unscoped, IAM-062, so the route authoriser's check, with any API key cap, is the whole authorisation). `GET /api/v1/profile-databases` lists databases with entity and pending-conflict counts. `GET /api/v1/profile-databases/{databaseId}/entities` lists entity summaries (origin, upstream presence, revision, override, pending and draft counts), including local and detached entities. `GET /api/v1/profile-databases/{databaseId}/conflicts` lists pending patches with `base`, `value`, `pendingUpstream` and the entity revision to send as `If-Match` to `…/conflicts/resolve` (PRF-044). All three page by id ascending (stable across renames and engines) with `limit`/`cursor` (API-024); repeat `kind` to filter by aggregate. A cursor is bound to its list, database and sorted kind set, and any other use returns 400 `cursor_mismatch` without echoing it (API-025). An unknown database is 404 `not_found`. Lists never return upstream documents, patch authors, name folds or `local_only`. The conflicts list reads its entities' revisions before re-reading the patches, so a listed revision is never newer than the values returned with it. A patch resolved in between is left out, so a page can be short while `nextCursor` is set.
- `NewWithOperations(backend, publicOrigin, notifications, compose)` also serves the operations that this package does not implement itself, through the same validation, credentials, origin check, authorization, metrics and problem documents. The composed server embeds `LiveOperations` and implements all methods of `gen.StrictServerInterface`. `internal/api/requestadapter` uses it for the request operations (TV and movie request lifecycle, quota reads, quota and slot-right policy, discovery and issues), and `cmd/bonnyread` serves that handler. `New` does not register those routes. `ServesOperation` reports which generated methods this package implements.

## Local first-Owner pairing

On Linux or macOS, set `BONNYREAD_LOCAL_ENDPOINT=default` to listen at
`<state>/run/bonnyread.sock`, or supply a Unix socket pathname in a dedicated
directory. The service account must be able to assign the `bonnyread` group.
That group and any comma-separated OS usernames in
`BONNYREAD_LOCAL_PAIRING_PRINCIPALS` need traverse access to the directories above
the socket's parent. The listener sets the parent and socket permissions
for the group and, on Linux, adds POSIX ACL entries for the explicit grants.
The server identifies each connection only from the kernel's peer
credentials: `SO_PEERCRED` and `SO_PEERGROUPS` on Linux, `LOCAL_PEERCRED`
(the credentials behind `getpeereid`) on macOS.
A configured endpoint fails to start if the platform cannot verify OS peers
or if the socket pathname is occupied.

macOS differs in three ways. `BONNYREAD_LOCAL_PAIRING_PRINCIPALS` naming any account
other than root or the service account stops startup, because the socket
cannot grant such an account access without extended ACLs; add the user to
the `bonnyread` group instead. Group membership counts only if the group is
among the 16 groups the kernel reports for the connecting process. The OS
account namespace is a random public value kept in
`<socket dir>/pairing-namespace`, because macOS has no machine identifier
readable without IOKit. Builds with the `osusergo` tag resolve the
`bonnyread` group only from `/etc/group`, so a directory-services group
stops startup.

This socket serves `GET /api/v1/meta`, `POST /api/v1/local/pair`, and
`POST /api/v1/local/pair/complete`. A native client first verifies the
server's OS credentials. It sends `{"device":{"name":"Desktop"}}` to begin
pairing. To create the first Owner, it sends the returned `pairingId`, the
same `device` object, and `username` and `password` to the completion
endpoint. The authorization is single-use, expires after ten minutes and
must be used by the same OS account on the same server process. If the
client enrols TOTP, it also sends `totp: {"secret":"…","code":"…"}` with
a randomly generated 160-bit seed encoded as unpadded base32 and a current six-digit code. TOTP is
required when the public listener is exposed beyond loopback. Completion
returns `deviceCredential` and, if enrolled, `recoveryCodes` once. Use
the device credential as an HTTP bearer. On later pairing a linked OS
user receives a fresh credential, and an unlinked user receives
`{"step":"sign-in"}`.

Unattended password-file bootstrap remains available. The endpoint is off
unless `BONNYREAD_LOCAL_ENDPOINT` is set; `bonnyread service install` sets it for system
services. The [desktop app](../../desktop/app/README.md) is the client.

### Windows named-pipe validation

On Windows, `BONNYREAD_LOCAL_ENDPOINT=default` listens at `\\.\pipe\bonnyread`. The
`Desktop pairing and first run` workflow installs the service, pairs and creates
the Owner on a Windows runner.
The transport in `internal/platform/localpeer` can be exercised independently with
`go test -timeout 60s ./internal/platform/localpeer` on a native Windows host. Its
tests use randomly named pipes and synthetic namespaces.

For a manual check of the cases below, use the `NT SERVICE\bonnyread` service
account (DEP-033) and desktop client on a disposable Windows host. The
service needs a stable
`HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid` and permission to query
client impersonation tokens. Cloned Windows installations must have distinct
machine identities. Pairing grants resolve to individual Windows user SIDs
before listening. See the [Windows pipe access rules](https://learn.microsoft.com/en-us/windows/win32/ipc/named-pipe-security-and-access-rights)
and [client token requirements](https://learn.microsoft.com/en-us/windows/win32/api/namedpipeapi/nf-namedpipeapi-impersonatenamedpipeclient).

The client must verify the pipe server process and its expected service SID
as specified by API-095 before sending credentials. It should open the pipe
with `SECURITY_SQOS_PRESENT | SECURITY_IDENTIFICATION` and request the
specific client access bits in `pipeClientAccess`. A generic write request
includes the right to create pipe instances and is denied for pairing
grants. The server pins the kernel token identity when it reads the first
bytes, so a client must open a new connection when its OS identity changes.

Exercise the service account, an explicitly granted standard user, an
ungranted user, both elevated and filtered Administrator tokens, and
LocalSystem. Verify remote connection rejection, refusal of an occupied
name, denial without usable token identity, and that LocalSystem pairing
does not create a linked OS identity. Exercise HTTP first-Owner pairing with
disposable state, including denial of completion from a different SID.
A Windows cross-build checks compilation only. A token query failure or
unavailable machine identity provides no alternate pairing path.
