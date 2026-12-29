# D40 torrent client library evaluation

**Decision:** Bonnyread keeps its native qBittorrent, Transmission, Deluge and rTorrent clients. [D40](../../docs/decisions.md#d40-torrent-clients-evaluate-libraries) confirms D29 and closes OPN-210 and OPN-211. The initial comparison used Bonnyread base `866d6785` and four pinned libraries. Subsequent runs include the native fixes from #399. It has its own Go module and uses a local replacement to exercise Bonnyread's real clients and `internal/platform/httpx`.

**Evidence.** **Measured** means the named test ran locally against a synthetic HTTP server, unless a Docker qualification run is cited. **Source** means the behaviour follows from the pinned code or a named repository file. **Inferred** means an estimate, recommendation or condition that still needs qualification. The local Docker command returned `Operation not permitted`. The folder-filtered [qualification workflow](../../.github/workflows/torrentclients.yaml) runs the same harness on GitHub’s Docker runner. Real-daemon observations are listed below. `qualify` prints the recorded findings for each pinned daemon. A probe must either pass or reproduce its precise recorded result. A new failure, a changed result, or a previously recorded failure that now passes fails the job.

## Native fix requalification

**Measured:** with the native fixes from PR #399, qBittorrent 4.6.7 and 5.2.4 passed cookie login, the lifecycle subset, lost-socket reconciliation and the substituted-403 probe. Both native versions dispatched exactly one add and returned an error after the proxy substituted the reply. Native rTorrent 0.9.8 observed the paused multi-file torrent. Candidate findings were unchanged. [Fixed daemon matrix](https://github.com/gpdl49/bonnyread/actions/runs/52455899731)

The one-attempt qBittorrent candidate also passed the substituted-403 probe. It still needs strict add acknowledgement handling, preservation of absent privacy fields, Qui URL redaction and error normalization. The fixed native client already provides these safeguards.

## Results

| Client | Transport and policy | Uncertain add and diagnostics | Operation parity | D40 decision |
|---|---|---|---|---|
| qBittorrent | **Measured:** candidate uses `httpx` through the injected client. Native constructor selects `httpx` internally. Both blocked cross-origin redirects and untrusted TLS in the probe. | **Measured:** fixed native and the one-attempt candidate sent one add after a substituted 403 on both 4.6.7 and 5.2.4. The default candidate sent two. Candidate logger exposed a synthetic Qui path key. | **Source:** strong endpoint coverage. Preserve privacy as unknown on older versions, validate add and version responses, and handle cookie, bearer and Qui separately. | Keep native. |
| Transmission | **Measured:** injected `httpx` works when the bridge moves URL userinfo into the Basic header. Both blocked cross-origin redirects and untrusted TLS in the probe. | **Measured on 4.0.6:** one dispatch on EOF for both. Candidate repeated a 409 carrying the current token; native rejected it. Candidate returned the raw RPC result on a daemon error. | **Source:** loses duplicate-vs-added and hash-scoped remove and set. Requires an explicit RPC v17 gate. | Keep native. |
| Deluge | **Source:** candidate only speaks direct TCP/TLS daemon RPC. It cannot use the Web UI or the HTTP policy. Its TLS config disables verification. Native uses Web JSON-RPC over `httpx`. | **Measured on 2.1.1:** one dispatch per implementation after reply loss. **Source:** candidate writes and reads one frame per call. No internal reconnect or add retry found. Optional logger prints decoded daemon replies. Native uses a single HTTP POST and stable errors. | **Source:** Web login and existing daemon connection semantics are missing. Direct RPC provides no file-priority setter in `Options`. | Keep native. |
| rTorrent | **Measured:** candidate takes `httpx` via custom HTTP client. Both blocked cross-origin redirects and untrusted TLS in the probe. | **Measured on 0.9.8:** one dispatch per implementation after reply loss. **Measured offline:** candidate returned a raw HTTP error body; native returned a stable error. | **Source:** useful XML-RPC primitives, with gaps in the typed client for managed-load receipt, lifecycle fields, file selection, free space and reannounce. | Keep native. |

### Pins, licences and maintenance

| Candidate | Exact pin and release date | Licence at pin | Dependency changes relative to Bonnyread and relevant activity |
|---|---|---|---|
| [autobrr/go-qbittorrent](https://github.com/autobrr/go-qbittorrent/tree/9ba755967cc8193d689359368e7d63b8198a467b) | **Source:** `v1.20.0`, `9ba755967cc8193d689359368e7d63b8198a467b`, 2026-12-10 | **Source:** MIT, see `LICENSE`. | **Source:** runtime adds semver/v3, retry-go, pkg/errors and x/exp. Bonnyread already selects newer x/net and x/sync. Upstream default branch had a sync change on 2026-12-22. Issue [#161](https://github.com/autobrr/go-qbittorrent/issues/161) concerns preserving cancellation causes with one attempt. Issue [#52](https://github.com/autobrr/go-qbittorrent/issues/52) concerns partial sync updates. Both were open when checked. |
| [hekmon/transmissionrpc/v3](https://github.com/hekmon/transmissionrpc/tree/94c1bf93f4cc0a3b6eb9a614026856aafccb29f9) | **Source:** `v3.1.0`, `94c1bf93f4cc0a3b6eb9a614026856aafccb29f9`, 2026-10-17 | **Source:** MIT, see `LICENSE`. | **Source:** go-cleanhttp and cunits/v2 are new runtime dependencies. v3 targets RPC v17. The latest commit checked was the release revision. No open GitHub issues surfaced when queried. |
| [autobrr/go-deluge](https://github.com/autobrr/go-deluge/tree/245951c9058483f9637d5e1a0f5ac11941c89828) | **Source:** `v1.4.0`, `245951c9058483f9637d5e1a0f5ac11941c89828`, 2025-05-03 | **Source:** GPL-2.0-or-later. `LICENSE` contains GPLv2 and `delugeclient.go:3–6` explicitly grants the option of any later version. | **Source:** adds gdm85/go-rencode. Upstream had a dependency maintenance commit on 2026-07-26. No open GitHub issues surfaced when queried. |
| [autobrr/go-rtorrent](https://github.com/autobrr/go-rtorrent/tree/ad1fa745eb1d313252f948f39e2c0367f28e28ef) | **Source:** `v1.13.0`, `ad1fa745eb1d313252f948f39e2c0367f28e28ef`, 2026-10-07 | **Source:** MIT, see `LICENSE`. | **Source:** adds pkg/errors to runtime imports. The upstream module graph also declares testcontainers-go and its dependencies for upstream tests. Default branch added version, torrent details and tracker announce on 2026-12-07. Those APIs are absent from the chosen release. No open GitHub issues surfaced when queried. |

**Inferred:** all four top-level licences are compatible with AGPL-3.0. Deluge can be used under GPLv3 and combined under GPLv3/AGPLv3 §13, consistent with D5a. Retain applicable notices and distribution obligations. Transitive licence verification belongs with any future adopted module graph. [GNU AGPLv3 §13](https://www.gnu.org/licenses/agpl-3.0.en.html#section13)

## qBittorrent

- **Source:** `WithHTTPClient` installs the candidate's cookie jar on the supplied client. The library defaults to five attempts and an environment-proxy transport. With an injected `httpx` client and outer redirects disabled, Bonnyread retains control of SOCKS, timeouts, trust and redirects. Set `RetryAttempts: 1` to avoid library-level replay. The configured policy disables inner retries in the spike. Neither native constructor nor application configuration exposes all of `httpx.Policy`.
- **Source:** `postMemoryCtx` calls `retryDo`. On POST it retries dial failures and also re-logs in on 403 in cookie mode. With one attempt it can still log in following a 403, while leaving the add unrepeated. The fixed native `call` refreshes the cookie and retries reads and repeatable state changes on 401 or 403. Add, delete and reannounce report an uncertain outcome. Native `httpx` retries GET/HEAD only. Use read-only hash/path reconciliation after a lost reply.
- **Source:** candidate supports cookie auth and bearer API keys. Qui can be addressed by a prefixed URL and anonymous inner auth by configuration. The library has no native Qui key abstraction. Its request errors and logs can include the full endpoint or query. Keep its logger discarded and map errors to stable, bounded errors at the API boundary. Preserve the URL validation and key handling in the native client.
- **Source:** candidate covers category creation, byte and URL/magnet adds, category/hash list, deletion, trackers, stop/start with version selection, tag mutation, file list and priority, reannounce, default path and free space via `sync/maindata`. Native code handles the 4.x pause/resume fallback and missing optional fields. Candidate `Torrent.Private` is a bool and conflates an omitted field with public; retain presence or gate it on the server's capability. Preserve typed tracker classification, status/space mapping and strict add confirmation. Incremental sync and `excluded_file_names` are outside today's native transport calls.
- **Measured:** `TestQbitUnrecognizedAddBody` reproduces a false success when an intermediary responds with an unrelated HTTP 200 text body. The candidate accepts text other than the exact failure marker. Native rejects it. Candidate can also accept a decoded JSON add result without native's positive-count test. **Inferred:** retain a strict add wire path if the injected client cannot preserve status, body and outcome semantics without reimplementing them.
- **Measured:** `TestQbitCookieLoginResponse` sends a 204 login with a session cookie. Both clients now use the cookie. The initial native run rejected this reply.
- **Measured:** `TestDiagnostics/qbittorrent` reproduces an injected logger printing a synthetic Qui path key. `TestAddAfterForwardedReplyFault/qbittorrent` shows that the default candidate resubmits after a downstream 403. Fixed native and one-attempt mode each return an error after one dispatch. The forged 403 represents an intermediary substituting a response after the upstream ACK. A genuine pre-dispatch auth rejection is a different case.

## Transmission

- **Source:** use v3 for RPC v17. Its `RPCVersion` compatibility boolean compares the library version against the daemon's *minimum*; the adapter needs an exact equality gate. `TorrentAdd` flattens the duplicate and added envelopes into one return value, so an existence preflight does not restore an atomic duplicate result.
- **Measured:** `httpx` rejects URL userinfo. The bridge puts the credentials into Basic auth and clears the URL before passing the request to `httpx`. Candidate `request` reissues a POST once for any 409. Native requires exactly one new nonempty token with no whitespace or comma. `TestAddAfterForwardedReplyFault/transmission` reproduces the same-token replay gap and the EOF behaviour. A different substituted token would meet native's retry condition.
- **Measured:** `TestDiagnostics/transmission` observes the raw daemon result in the library error. A typed status or generic error boundary is required before logging.
- **Source:** candidate has session arguments, hash reads, tracker stats, add, stop/start/reannounce, file list, labels, files-unwanted and free-space. Mutations for delete, labels and file selection take numeric IDs. The prototype resolves the ID by hash first. Native expresses those mutations directly by hash. The library parses top-level `wanted` as numeric values. Bonnyread's native file decoder accepts bools and 0/1 for the 4.0.x variation. Preserve the exact version gate, duplicate result, category filtering, robust file selection and read reconciliation.

## Deluge

- **Source:** v2 uses direct TCP/TLS and rencode/zlib framing, rather than the Web UI cookie and connected-daemon credential contract. Source has no custom dialer or verified TLS injection. A logger can print decoded response content, exceptions can carry daemon strings, and debug mode stores raw response buffers. Native expects an already-connected Web UI and transmits no direct daemon credentials. The accepted connected-daemon identity gap remains OPN-212.
- **Source:** candidate covers byte/magnet add, status/list, free space for a caller-supplied path, pause/resume, reannounce and removal. It does not expose the Web default download-location getter and does not expose `file_priorities` in `Options`. Native's typed classification, duplicate refusal, paused-add confirmation and resume fencing would remain Bonnyread code.
- **Inferred:** switching the control protocol would change configured endpoints, credentials and security properties. A thin compatibility wrapper cannot supply the existing Web UI contract.

## rTorrent

- **Source:** candidate can inject `*http.Client` with Basic auth retained. `xmlrpc.Client.Call` does a single POST and exposes both `Fault` strings and up to 512 bytes of HTTP error text. `TestDiagnostics/rtorrent` reproduces the latter. Native XML parsers do not put faults in errors; its successful status DTO includes a daemon message, which the application must classify before rendering.
- **Source:** candidate covers raw-torrent and magnet/URL loading, list/lookup, erase, files, start/stop and coarse progress/rates. It has no typed equivalent for the managed path and marker receipt, pinned-version negotiation, space in the managed root, private/metadata/last-state getters, file-priority update or reannounce at this pin. No platform-local payload removal belongs in the library. Low-level XML-RPC could express missing operations, with Bonnyread retaining metainfo and scalar validation, command argument validation, duplicate and receipt semantics, tracker classification, and filesystem containment.
- **Inferred:** replacing just XML codec/HTTP calls would trade a small amount of code for a new response-validation and sanitization boundary.

## Real-daemon observations before the native fixes

**Measured, first qualification run:** native Transmission 4.0.6 and Deluge Web 2.1.1 passed the file lifecycle subset. Direct Deluge 2.1.1 passed the candidate lifecycle subset and lost-reply probe. The relay observed one add and one upstream response, the candidate returned an error, and a separate Web API read confirmed the torrent by hash and path. [Qualification run 52449642474](https://github.com/gpdl49/bonnyread/actions/runs/52449642474)

**Measured, harness issues in the first run:** the qBittorrent containers exited before opening the test API. The pinned images launch `/app/qbittorrent-nox` and the runner now uses that path. Some accepted Transmission and Deluge Web replies passed through the fault proxy, so the run could establish add visibility but could not measure a lost reply on those paths. The corrected proxy explicitly requests identity encoding and decodes the protocol success envelope. The rTorrent harness compared its content directory with its base save path and treated the XML-RPC parameter list as a scalar. Those comparisons are corrected. The Transmission candidate now checks free space for the configured download directory, as the native client does. A paused add does not establish that its destination directory exists.

**Measured on the corrected runner:** the following results are from [qualification run 52451568380](https://github.com/gpdl49/bonnyread/actions/runs/52451568380). The lifecycle subset includes the actions shown in the test log and checks add and removal by hash and path.

| Real daemon | Native | Candidate |
|---|---|---|
| qBittorrent 4.6.7 | Lifecycle and lost-socket probes passed. It sent a second add after a substituted 403. | Lifecycle and lost-socket probes passed. Default sent a second add after a substituted 403. One-attempt mode sent one add and returned an error. |
| qBittorrent 5.2.4 | Real login returned HTTP 204 with a session cookie. The native client failed authentication, blocking its add probes. | Lifecycle and lost-socket probes passed. Default sent a second add after a substituted 403. One-attempt mode sent one add and returned an error. |
| Transmission 4.0.6 | Lifecycle and lost-socket probes passed. It returned an error after a same-token 409 with one dispatch. | Lifecycle and lost-socket probes passed. It sent two adds and returned success after the substituted same-token 409. |
| Deluge 2.1.1 | Web lifecycle and lost-socket probes passed. | Direct TLS lifecycle subset and lost-socket probes passed. |
| rTorrent 0.9.8 | Add receipt, status, listing, free space, file operations, controls, erase and lost-socket probe passed. The separate observation of a paused multi-file torrent failed. | Lifecycle subset and lost-socket probe passed. |

- **Measured on real daemons:** `TestLive/transport` passed for all five images. The qBittorrent, Transmission and rTorrent candidates reached their real API through the injected `httpx` client, SOCKS5 relay and a TLS reverse proxy trusted only by that client. All four native clients rejected the untrusted proxy certificate. Direct Deluge accepted the relay’s ephemeral certificate during its binary lost-reply probe, consistent with its TLS configuration. Redirect and timeout faults were measured separately in the offline probe. [Qualification run 52452137020](https://github.com/gpdl49/bonnyread/actions/runs/52452137020)
- **Measured real/fixture discrepancy, qBittorrent:** The pre-fix native qBittorrent 5.2.4 cookie probe failed before its lifecycle checks. The daemon returned 204 with a session cookie, the reply now covered by `TestQbitCookieLoginResponse`. The 4.6.7 probe also reproduced the pre-fix native 403 replay. After the substituted 403s, read-only reconciliation confirmed the first add had taken effect.
- **Measured real/fixture discrepancy, rTorrent:** **Measured:** the pre-fix `TestLive/native/lifecycle/observe` rejected a paused multi-file load whose `d.base_path` was empty. The other native lifecycle checks passed. **Source:** `d.base_path` reads libtorrent’s frozen root for a multi-file torrent, which libtorrent populates on open. A paused load can expose `d.directory_base` before that frozen path exists. [rTorrent getter](https://github.com/rakshasa/rtorrent/blob/v0.9.8/src/command_download.cc#L72-L78) · [libtorrent file-open code](https://github.com/rakshasa/libtorrent/blob/v0.13.8/src/torrent/data/file_list.cc#L484-L487)
- **Measured, Transmission policy gap:** run `./run-containers.sh transmission` and inspect `TestLive/library/lost-add-auth-response`. The upstream daemon already accepted the add, the proxy replaces the reply with a 409 carrying the current token, and the candidate issues a second add. The native client rejects that response. With a dropped socket both send one add, return an error and leave the expected hash/path visible.

## Code removal estimate

**Measured:** physical lines including comments/blank lines in top-level non-test Go files under each native package. Test fixtures, `TorrentAdapter`, app policy, metainfo verification and shared tracker classification are excluded. **Inferred:** gross old lines that could be removed and new adapter lines that would replace them if adoption were attempted. These ranges are review estimates based on which methods the candidate can replace, rather than counts from a production rewrite.

| Client | Native lines | Gross removable | New adapter lines | What stays |
|---|---:|---:|---:|---|
| qBittorrent | 647 | 400–500 | 170–280 | Auth/config guards, strict add semantics, response normalization and tracker classification |
| Transmission | 506 | 240–330 | 150–230 | Strict add and duplicate receipt, version/auth guards and native-equivalent hash mutation handling |
| Deluge | 802 | 0 with the existing Web UI contract | 0 with the existing Web UI contract | Entire Web transport and lifecycle logic |
| rTorrent | 1,319 | 170–300 | 110–200 | Most lifecycle and receipt code, path validation, fault classification and missing typed operations |

## Reproduce

**Measured locally:** Go 1.27.5 on macOS arm64. From this directory, run:

```sh
go test -v -race -count=1 ./...
go vet ./...
sh -n run-containers.sh container/start.sh
```

**Source:** the offline tests use in-process HTTP fixtures and a loopback SOCKS5 relay. They exercise custom trust, redirects, timeout/cancellation, add EOF, substituted auth/session replies and diagnostic markers. A test may pass by reproducing a candidate defect. The test names in the findings identify these reproductions. Deluge's native Web authentication error is exercised offline. Direct Deluge's binary retry and RPC diagnostics conclusions are source findings.

**Source:** run on a Docker Engine with Linux amd64 or arm64 containers. For qBittorrent first, run `./run-containers.sh qbit4 qbit5`. Run `./run-containers.sh` for the full matrix. The script pins the image by manifest digest, starts daemons with `--network none`, publishes no ports, and runs a cross-compiled test binary in each daemon's own network namespace. The torrent is generated in test code, marked private and has only a loopback announce address. Configuration disables discovery on each daemon. No seed process or public tracker is used.

| Target | Daemon version | Pin in runner |
|---|---|---|
| `qbit4` | **Source:** qBittorrent 4.6.7 | linuxserver/qbittorrent, `sha256:d0e89cc6b164dc3df15020d811fbab482f2fae98bd386a581b0d12a3b83e1898` |
| `qbit5` | **Source:** qBittorrent 5.2.4 | linuxserver/qbittorrent, `sha256:1ea873647c43d566f251a7122aee330b184509c57ee3257ed19f62dac0f8f24b` |
| `transmission` | **Source:** Transmission 4.0.6, RPC 17 | linuxserver/transmission, `sha256:452310cb020c036d293e879698097acb6cc653db2676610bf8e3b58a3f4d2af5` |
| `deluge` | **Source:** Deluge 2.1.1, Web and v2 daemon RPC | linuxserver/deluge, `sha256:87820bb69210807122163626c591a5a832ab6dc3654df21d26256e7cc01ceaf7` |
| `rtorrent` | **Source:** rTorrent 0.9.8, nginx HTTP to SCGI | crazymax/rtorrent-rutorrent, `sha256:d919aa33e08b95b87670502f174dfee4d83050cd70a9a9597ef94e9ebfdac6de` |

**Source:** the live proxy waits for an upstream add reply before dropping the downstream socket. A separate daemon client checks for the expected info hash and save path, and the test records total dispatches, acknowledged replies and the caller's outcome. Transmission's genuine pre-add CSRF negotiation runs during the probe. Deluge uses a TLS relay for the direct daemon RPC to drop the reply after a full response frame; the Web client verifies the result independently. The lifecycle probes run file add, list, file inspection and supported control/removal paths. They exercise route acceptance and file count, with selective readback of add/remove state. They do not assert every field or run Bonnyread's entire app lifecycle suite.

**Coverage limits:** the matrix covers the pinned daemon builds and the operations listed above. Bearer and Qui integration, magnet and URL adds, completion and seeding transitions, and broader state, priority, proxy, TLS and fault combinations remain unverified.
