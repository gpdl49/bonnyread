# NZBFast review: spec impact of an NZBFast-only Usenet client

> Review note (2026-09-29), one of four inputs to [design/nzbfast-integration.md](../../design/nzbfast-integration.md). The background notes it cites (`api.md`, `engine.md`, `platform.md`) were working notes; where they differ, [analysis/nzbfast.md](../nzbfast.md) is authoritative. Claims found to contradict that analysis or the NZBFast source are marked **[Corrected]** inline. Recommendations here are inputs, not decisions; the design doc records which were adopted.

Input decision (user, 2026-09-29): bonnyread supports **only NZBFast** for Usenet (no SABnzbd, NZBGet, NzbVortex, Pneumatic, Usenet blackhole, and no use of NZBFast's SAB/NZBGet facades as the contract), with a tighter integration than the SAB-compatible API.

Sources read: `docs/spec/CONVENTIONS.md`, `docs/decisions.md` (D2, D5, D7, D14, D19, D20), `docs/design/downloads.md`, `docs/design/import.md`, `docs/design/open-issues.md` (A1, A10), spec files 00, 01, 03, 04, 05, 06, 10, 11, 12, 13, 14 and 15, plus the NZBFast research notes `api.md`, `engine.md` and `platform.md` (NZBFast @ 370da77, v1.7.1). I spot-checked four claims against `submodules/nzbfast`:
- The UUID/exact dupe key (`dupe.rs:80-100`).
- History `name`/`nzb_name` (`history.rs:1205`).
- Webhook headers: there is no auth header, only an HMAC signature (`hooks.rs:755-790`).
- SAB queue rows carry no output directory (`sabcompat.rs`); only NZBGet history rows have `DestDir`.

---

## 0. Headline conclusions

1. **The structure of the spec survives.** The Download row, the phase/retention axes, markers, snapshots, the pure policy evaluator, the reason policy, the import journal and multi-slot targets all map onto NZBFast's job model. Nothing in D20 needs to change.
2. **The Usenet parts of `05-downloads.md` need rewriting, not deleting.** The generic Usenet wording (SAB `nzbname`, NZBGet PP parameters, text classifiers, a Usenet blackhole) becomes one NZBFast adapter. That adapter has an explicit **completion rule**, a **typed failure-token mapping** and a small set of **NZBFast-only capability interfaces**.
3. **Five places where NZBFast semantics break current requirements.** Each needs an amendment:
   - **Locked or blocked completions.** A job can finish `Completed` but password-locked or unpack-blocked. DLD-042 has no `downloading → import_blocked` edge.
   - **Auto-retry reads as failed.** An auto-retry shows as `Failed` with `auto_retry_at`. DLD-055 would fail and blocklist it.
   - **Some failures are not the release's fault.** Transport, restart and disk-full failures are `Failed` but must not be blocklisted. Today DLD-055 blocklists every client `FailReason`.
   - **In-progress folders are invisible to housekeeping.** There is no incomplete folder, and queue rows carry no output path. DLD-106 cannot tell which folders are in progress, so it could quarantine one.
   - **Webhooks cannot authenticate the bonnyread way.** They carry only an HMAC signature, and IAM-003 plus DLD-026 have no auth path for that.
4. **The torrent side is unaffected.** Keep the `Client` interface: torrent (4 adapters plus blackhole) and DDL still need it. NZBFast becomes one implementation plus optional capability interfaces.
5. **The largest risks are operational, not modelling:**
   - NZBFast has no API versioning and no stability promise. The "native" keys we would rely on are the least stable part.
   - It is a single-instance SPOF with a bus factor of about 1.
   - It releases weekly.
   - Global settings must be forced off (rename, dupe hold, identity lookup and others).
   - It has no Windows service mode, which clashes with desktop topology A.

---

## 1. Inventory of affected requirements

Verdicts: **K** = keep unchanged, **A** = amend (sketch given), **D** = delete, **N** = new requirement. The new decision should be recorded as **D21** (sketch in §5). Under CONVENTIONS it then overrides the design docs.

### 1.1 `docs/decisions.md`

| Ref | Topic | Verdict | Amendment sketch |
|---|---|---|---|
| D2 | "Download handling (policies and extraction)" in P1 | K | — (still true) |
| D5 | Licence list | A | Add a note: NZBFast is GPL-3.0-or-later and integrated over HTTP only, so there is no licence propagation. If an installer co-ships the NZBFast binary, it carries GPL-3 source-offer and licence obligations for that binary. Linking `nzbfast-ffi` is ruled out. |
| D14 / D20 (D14 amended) | Polling per client, shared paths | A | Add: an external Usenet client is outside bonnyread's HA. NZBFast is a single stateful process, one per client row, and a SPOF for Usenet. bonnyread HA only guarantees that polling and dispatch survive node loss. |
| (new) D21 | NZBFast-only Usenet | N | See §5. |

### 1.2 `docs/design/downloads.md` (design rationale; D21 overrides it, and it should be edited for consistency)

| § | Topic | Verdict | Amendment sketch |
|---|---|---|---|
| §1.1 O4 | "Usenet repair/unpack failure, encrypted RAR → fail + blocklist" | A | "A download NZBFast reports as a *final* release failure (`fail_kind ∈ {missing, unrepairable, gone, preflight}`) is failed, blocklisted and optionally re-searched. Client-side failures (`transport`, `local`, disk full) are retried, not blocklisted. A password lock is a user hold, not a failure." |
| §1.1 O19 | Blackhole for users without an API client | A | Torrent blackhole only. |
| §3.1 item 4 | Text classifiers "SABnzbd `fail_message`" | A | For Usenet, classify NZBFast's stable tokens (`fail_kind`, `fail_hint`, `fail_action`); `fail_message` is display-only. Tracker-text classifiers stay. |
| §3.2 diagram | Adapter list includes sabnzbd, nzbget, blackhole | A | qbittorrent, transmission, deluge, rtorrent, **nzbfast**, torrent blackhole, aria2 (later), ddl. |
| §3.3 Caps | `ClientMarker … NzbName \| PPParam`, `Unpacks (SABnzbd, NZBGet)`, `Push … SAB/NZBGet scripts` | A | Marker kinds become `InfoHash \| NzbName \| FileName \| JobID`. `Unpacks`: NZBFast. `Push`: `None \| CompletionHook \| SignedWebhook`. |
| §3.3 Observation | `FailReason` enum | A | See DLD-021. |
| §3.3 Supported clients | SABnzbd, NZBGet, Usenet blackhole; "Dropped: … NZBVortex, Pneumatic" | A | Usenet: NZBFast only (≥ pinned version). Dropped: SABnzbd, NZBGet, NzbVortex, Pneumatic, Usenet blackhole, and NZBFast's SAB/NZBGet facades as contracts. |
| §3.3 Blackhole | `.torrent`/`.nzb` | A | `.torrent` only. |
| §3.3 Remote path mappings | Generic | K | NZBFast reports `storage` verbatim and has no path translation, so mappings remain the fix for container path differences. |
| §3.3 Polling vs push | Generic push hint endpoint | A | The NZBFast adapter polls the revisioned `mode=dashboard` feed. NZBFast lifecycle webhooks are push hints to a signed endpoint (see DLD-026). |
| §3.4 `DownloadClient.kind`, `client_ref` comment ("nzo_id \| nzbget id") | Schema | A | kind: remove `sabnzbd`, `nzbget`, `blackhole_usenet`; add `nzbfast`. client_ref: `nzo_id`. |
| §3.5 Markers | SABnzbd `nzbname`, NZBGet PP param, blackhole | A | NZBFast: `nzbname=<download uuid>`, echoed as history `name`. This also leaves the dupe smart key empty (a UUID has no key). |
| §3.5 Completion | "SAB history Completed" | A | See DLD-036. |
| §3.8 Trigger | "SABnzbd and NZBGet unpack" | A | NZBFast unpacks in-stream; xtractr runs only if archives remain (nested depth > 5, or NZBFast's `unpack_blocked_by`). |
| §3.9.1 Payload | `client_done` for Usenet | K | — |
| §3.10 Usenet and blackhole | `RemoveCompletedDownloads` | A | NZBFast `mode=history&name=delete&del_files=1` after import. Requires `delete_to_trash=false`, or files land in the OS trash. |
| §4.3 Walkthrough | SABnzbd | A | Rewrite as NZBFast: add with `nzbname=<uuid>`, `cat=bonnyread-tv`, `script=None`, `password=<per-indexer>`; history row `Completed` with `move_pending=false` and `password_required=false`; `storage` goes through path mapping. |
| §6.1 item 3 | D19 text matching at client boundaries | A | For Usenet this is mostly moot: NZBFast exposes stable failure tokens. It remains true for trackers. |

### 1.3 `docs/design/import.md`

| § | Topic | Verdict | Amendment sketch |
|---|---|---|---|
| I6 / §3.2 stage 1 | "still unpacking" folder check | K | NZBFast never uses `_UNPACK_`. Download sources rely on the lifecycle (IMP-009). |
| §3.2 stage 1 ignore globs | — | A | Default ignores: `.nzbfast.*` (journal, manifest), `*.nzbfast-partial`, `.nzbfast-*` (trash, replaced, holds, repair slabs, nest). |
| §3.8 shared storage | Download/library on one filesystem | K | The NZBFast download root must sit on the library filesystem for rename-moves. |

### 1.4 `docs/spec/00-overview.md`

| Ref | Verdict | Amendment |
|---|---|---|
| Glossary line 180 "Download client" | A | "…qBittorrent, Transmission, Deluge, rTorrent, NZBFast, aria2 (later), torrent blackhole, or the built-in DDL downloader." |
| §3 app table | A (optional) | Add a note: SABnzbd/NZBGet are not replaced. Usenet transfer is delegated to an external NZBFast (D21). |

### 1.5 `docs/spec/01-architecture.md`

| Ref | Verdict | Amendment |
|---|---|---|
| Diagram "download clients (qBittorrent, SABnzbd, …)" | A | "(qBittorrent, NZBFast, …)". Also show inbound signed webhooks from NZBFast into the API. |
| ARC-032 / ARC-033 (per-client poll schedule, `dlclient:<id>`) | K | This already fits a single NZBFast instance polled by any node. |
| ARC-034 (leases only for long-lived connections) | K | Do **not** introduce a lease for NZBFast. It has no long-lived connection (no SSE/WS). |
| ARC-044 (idempotent vs external systems) | A | Example: "…torrents deduplicated by infohash, NZBFast jobs by the `nzbname` UUID marker". |
| Work-placement table | A | Add a row: "NZBFast webhook ingest → any `api` node → converted to a poll hint". |

### 1.6 `docs/spec/03-acquisition.md`

| Ref | Verdict | Amendment |
|---|---|---|
| ACQ-129 (authenticated URLs fetched by acquisition, handed over as bytes) | K | This settles "upload, not URL" for NZBFast (`mode=addfile`), unless the user decides otherwise (Q1). |
| ACQ-131 NZB validation | K | NZBFast re-parses; keeping our validation gives an early typed failure. |
| ACQ-127 payload | A (optional) | Add `nzb_post_hash` (hash of the sorted message-ids) to the NZB payload, as a Usenet analogue of `info_hash` (see DLD-090). |
| ACQ-007 client hint | K | — |

### 1.7 `docs/spec/04-evaluation.md`

| Ref | Verdict | Amendment |
|---|---|---|
| EVL-056 `Retention` intake check | A | When no retention limit is set, derive the limit from the NZBFast client's enabled servers: max `retention_days` from `get_config` servers, cached with the client health check. |
| EVL-058 blocklist identity `(indexer, guid)` | A (optional) | Also match `nzb_post_hash` when present (catches the same post on another indexer). |
| EVL-092 (multi-title pack → one grab per Title) | A (flag) | The same NZB submitted twice collides with NZBFast's message-id twin check (`dupe_post_collision`, held or failed). qBittorrent has the same problem with one hash. Propose: one Download with targets across Titles, or the second grab attaches (extend EVL-091 across Titles for the same release identity). Raise as an OPN item. |
| EVL-096 `ClientUnavailable` | K | NZBFast down → hold. |
| (new, optional) | N | Optional pre-grab availability check using NZBFast `nzb_preview` (health and completable verdict). Strictly advisory; it can produce a `Fallback` or a `Defer` finding. See Q7. |

### 1.8 `docs/spec/05-downloads.md` (main impact)

| Req | Topic | Verdict | Amendment sketch |
|---|---|---|---|
| Scope para | "P1 (torrent and Usenet clients, blackhole, …)" | A | "P1 (torrent clients, NZBFast, torrent blackhole, …)"; P2 "(additional torrent adapters)". |
| Concepts: Download client, Marker | SABnzbd `nzbname`, NZBGet PP param, blackhole | A | Marker examples: info hash, NZBFast `nzbname` (download UUID), torrent-blackhole file name, DDL job id. |
| DLD-001–004 | Ownership, typed reasons | K | — |
| DLD-005 | Text classifiers (SAB/NZBGet messages) | A | "Where a client reports state only as text (tracker messages), classify at the adapter. For NZBFast the adapter **MUST** map the stable tokens `fail_kind`, `fail_hint`, `fail_action`, `auto_retry_why` and the `activity` outage tokens, and **MUST NOT** match `fail_message`. Unknown tokens map to `Other` and raise a health warning." |
| DLD-007 | Push only triggers a poll | K | It applies to NZBFast webhooks too. |
| DLD-008–012 | Hand-off | K | DLD-012 private flag is torrent-only already. |
| DLD-013 | Submit steps | A | Step 5 for NZBFast: `mode=addfile` (multipart) with `nzbname=<uuid>`, `cat=<category>`, `priority` (Q10), `pp=3`, `script=None`, `password=<per-indexer/release password>`. Treat a non-empty `held[]` in the reply as `DuplicateHeld` (DLD-021). |
| DLD-014 | Idempotent on marker | A | For NZBFast, "marker present" = a queue or history row whose `name` equals the UUID. Look it up with `search=<uuid>`, then match exactly (ids are prefix-ambiguous). This is check-then-add under the `download:<id>` concurrency key. Note: NZBFast has no idempotency key, so an HTTP timeout after acceptance is repaired by reconciliation, not prevented. |
| DLD-016 | Superseded cancel on Usenet | K | For NZBFast, the cancel is `queue delete del_files=1`. |
| DLD-017 | `Client` interface + optional capabilities | A | Keep the core interface. Add optional interfaces (discovered by type assertion, gated by Caps):<br>- `PasswordSetter` (NZBFast `set_password`)<br>- `Retrier` (`mode=retry`, same ref)<br>- `AvailabilityProber` (`nzb_preview`)<br>- `ManagedConfig` (read, verify and apply client settings)<br>- `ChangeFeed` (revisioned poll plus event cursor)<br>- `EventVerifier` (verifies inbound webhooks)<br>`Labeler`, `Stopper` and `FileSelector` are not implemented by NZBFast. |
| DLD-018 | Caps list | A | Marker kind: remove `pp_param`. Push kind: add `signed_webhook`. Add `RetryPending` (client may auto-retry under the same ref), `LockedCompletion` (can finish locked), `ContentFacts` (media probe on rows) and `AvailabilityProbe`. |
| DLD-019 | Payload union incl. `NZB` | K | — |
| DLD-020 | Snapshot `Complete` | A | For NZBFast, a snapshot is complete only if:<br>- `mode=queue` and `mode=history` both answered;<br>- history was fetched with `nzo_ids=` for every tracked ref (this bypasses the default 500-row limit), or fully paged;<br>- `events_reset` handling succeeded.<br>A daemon restart (a new `seq` epoch) forces a full, non-incremental resync. |
| DLD-021 | Observation fields, `FailReason` enum | A | `FailReason ∈ {None, UsenetMissingArticles, UsenetRepairFailed, UsenetUnpackFailed, UsenetPostGone, Encrypted, DuplicateRejected, DiskFull, ClientTransient, ClientInterrupted, Other}`. Add:<br>- `StateDetail` values `PostProcessing`, `RetryPending{at}`, `DuplicateHeld{of}`, `Deferred`, `ServerOutage`, `Locked`, `UnpackBlocked`<br>- `Health{bucket, completable}`<br>- `ContentFacts{res, vcodec, hdr, mismatch}` (advisory)<br>See §2 for the full mapping. |
| DLD-022 | Base category `bonnyread[-kind]` | A | For NZBFast, categories are auto-registered on first add. The adapter **MUST** verify that no Smart Folder rule retargets them (rules override `cat=`) and that `cat_meta.dir` is empty or known. Lifecycle labels: none (NZBFast `labels` are its own). |
| DLD-023 | Client selection | K | It still covers several NZBFast instances (Q5). |
| DLD-024 | Remote path mappings | K | Add a note: NZBFast `storage` is verbatim, so a mapping is needed when the containers' mount paths differ. |
| DLD-025 | Health check per client | A | For NZBFast, add checks for:<br>- `mode=version` `nzbfast` version ≥ the pinned minimum and within the tested range (Q6);<br>- managed-setting drift (DLD-N1);<br>- `servers_configured`;<br>- `warnings` (password prompts, disk, quota);<br>- webhook target health (`notify_health`);<br>- instance identity (DLD-N4);<br>- the full API key (not the nzbkey), because `get_config`, `retry` and `set_password` need it. |
| DLD-026 | `POST …/download-clients/{id}/notify`, scoped API key, body ignored | A | NZBFast webhooks cannot send a bonnyread credential: they carry only `X-NzbFast-Event`, `X-NzbFast-Delivery` and `X-NzbFast-Signature: sha256=HMAC(secret, body)`, and IAM-003 forbids query credentials. Add: "For `kind=nzbfast` the endpoint **MUST** also accept a request with no bonnyread credential when `X-NzbFast-Signature` verifies against that client's generated webhook secret. Such a request may only trigger a debounced poll. Replays are harmless and deduplicated by `X-NzbFast-Delivery`." Needs a matching IAM amendment (§1.12). Alternative: poll only (Q2). |
| DLD-027 | P1 adapter table | A | Remove the SABnzbd, NZBGet and Usenet blackhole rows. Add: "NZBFast ≥ vX \| usenet \| native (`/api?mode=` JSON, native keys) \| `nzbname` = Download UUID \| `Unpacks`, `RetryPending`, `LockedCompletion`, `AvailabilityProbe`, signed webhooks; failures from stable tokens". |
| DLD-028 | Later adapters (Aria2, Flood, …) | K | Torrent only. Add: "No further Usenet adapters (D21)." |
| DLD-029 | MUST NOT list | A | Add SABnzbd, NZBGet (all versions), Usenet blackhole, and "NZBFast through its SABnzbd or NZBGet facades" to the existing list. |
| DLD-030 | Blackhole | A | Torrent blackhole only: drop `.nzb` and "Usenet blackhole". |
| DLD-031–033 | DDL | K | — |
| DLD-034 | Match by `(client_id, client_ref)` or marker | A | Add: for NZBFast, match on the **marker first**. `nzo_id` restarts at 1 on a fresh NZBFast install (it is a per-install counter). A `client_ref` hit whose `name` ≠ marker is a foreign item, not ours (DLD-N4). |
| DLD-035 | Adaptive polling | A | For NZBFast, polls use `mode=dashboard&queue_rev=&history_rev=&events=<cursor>`, so an unchanged state costs one small response. Intervals are unchanged. |
| DLD-036 | Completion settles | A | "A Usenet (NZBFast) item is complete only when **all** of these hold: a history row exists with SAB `status=Completed` (not `Moving`); `move_pending=false`; `finalizing` is absent or false (**[Corrected]** `finalizing` is not a history-row key; post-processing completes before park, so a history row is never mid-finalize and this clause is moot); `password_required=false`; `unpack_blocked_by` is empty. Queue rows (including `Verifying`/`Repairing`/`Extracting`/`Moving`) are never complete, because files are written in place from the first article. A history row `Failed` with non-null `auto_retry_at` is **not** terminal." |
| DLD-037 | Unmanaged items in our category | K | For NZBFast, this means rows in a `bonnyread*` category whose name is not a known UUID. |
| DLD-038 | Adopt unmanaged | K | OPN-015. |
| DLD-039 | Vanished | A | Add: NZBFast history retention (`history_keep_count`/`_secs`) may drop rows. The managed config should keep both at 0, or at least above bonnyread's import-blocked horizon. |
| DLD-040/041 | Phase and retention enums | K | — |
| DLD-042 | Transition table | A | Add `downloading → import_blocked` with the trigger "settled client completion that is locked or unpack-blocked (`extract_password_required`, `extract_unsupported`)". Add `import_blocked → downloading` with the trigger "user supplied a password to a client with `PasswordSetter`, or the user retried a client-side failure". |
| DLD-043/044 | CAS, writers | A | The poll job also writes `downloading → import_blocked` (DLD-042 addition). |
| DLD-045 | Retention transitions | A | "For NZBFast, `active → removed` after import or failure through the history or queue delete with `del_files` per the removal settings. `retention=removed` requires the API to have acknowledged the delete." |
| DLD-046 | Stuck-phase alerts | K | `extracting` rarely applies to Usenet now. |
| DLD-047–050 | Multi-slot | K | NZBFast has no view of slots. |
| DLD-051/052 | Clocks | A | Clock inputs for NZBFast: `Downloaded` = `mb − mbleft`. `DownRate` = `job_bps` for the live row only. Only one job downloads at a time; other rows are client-queued (clocks frozen). `Deferred` rows freeze clocks too. |
| DLD-053 | Degraded gate | A | Add: an NZBFast server outage (`activity ∈ {server_refused, server_capacity, server_unreachable}`, or `offline`) sets the client `degraded` (Δ = 0). Quota spent (`quota.reached`) and `min_free` pauses count as client-paused. |
| DLD-054 | Conditions and applicability | A | `no_progress`: add usenet, using `job_bps`/bytes on the live row. Add a new condition `unavailable` (usenet with `AvailabilityProbe`): `health.completable = no`, or the health bucket is red for N s. |
| DLD-055 | Immediate conditions: any client `FailReason` → fail + blocklist + redownload | A | "`all_files_skipped`; a *release* `FailReason` (`UsenetMissingArticles`, `UsenetRepairFailed`, `UsenetUnpackFailed`, `UsenetPostGone`, `Encrypted` when the client cannot unlock) → fail + blocklist + redownload. *Client* reasons (`ClientTransient`, `ClientInterrupted`, `DiskFull`) **MUST NOT** blocklist. They go to `import_blocked` (disk) or a client retry (`Retrier`) with backoff, capped at 3, then fail without blocklist. `RetryPending` is not a failure." Also decide Encrypted vs locked (Q9). |
| DLD-056/057 | Policy scope, actions | A | `stop` (Stopper) is unavailable for NZBFast. Map it to pause, or mark the action inapplicable. |
| DLD-058 | Default disposition `remove_data` for Usenet | K | — |
| DLD-059 | Seeded policies | A | Add Usenet defaults: `unavailable` → 0 s → fail (blocklist, search, remove_data); `no_progress` usenet → 2 h, min 50 MB → fail (search, no blocklist). Tag [OPN-012]. |
| DLD-060/061 | Simulate, clocks in API | K | — |
| DLD-062–066 | File-content policy | A (minor) | DLD-064 checkpoint 2 does not apply to NZBFast (no FileSelection); `on_blocked` applies. Optionally checkpoint 1 may strip plain blocked files from the NZB before upload. Not recommended for archive sets, because it breaks PAR2 coverage. |
| DLD-067 | qBit glob push | K | — |
| DLD-068 | Extraction trigger | A | Text: "…`auto` and the client does not `Unpacks` (NZBFast unpacks), **or** archives that are not media containers remain after client completion (for example past NZBFast's nested depth 5)". |
| DLD-069–071 | Staging | K | — |
| DLD-072 | xtractr, passwords | A | For NZBFast, the per-indexer or release password is passed at `addfile` (`password=`). "Supply password" on a locked NZBFast download calls `PasswordSetter` first, which re-runs NZBFast's finalize. xtractr remains for torrents and residual archives. |
| DLD-073 | Extraction errors | A | Add the source: `extract_password_required` and `extract_unsupported` may also come from the client (`password_required`, `unpack_blocked_by`) via DLD-042's new edge. |
| DLD-075–081 | Processing hold | K | The adapter **MUST** pass `script=None` so no NZBFast post-script mutates files. The global `pre_queue_script` is part of managed config. |
| DLD-082/083 | Import hand-off, `client_done` | K | Source = mapped `storage` of the history row. |
| DLD-084–088 | Reason policy | K | — |
| DLD-089 | Fail handler | K | — |
| DLD-090 | Blocklist identity | A (optional) | Usenet identity `(indexer_id, guid)`, plus `nzb_post_hash` when known. |
| DLD-094 | User actions | A | "supply an archive password" routes to the client's `PasswordSetter` when the lock is client-side. Add "retry in client" (`Retrier`) for client-side failures. |
| DLD-095–103 | Seeding manager | K | Torrent only. |
| DLD-104 | Usenet removal after import | A | "…through NZBFast `mode=history&name=delete&value=<nzo_id>&del_files=1`. The managed config **MUST** set `delete_to_trash=false`, otherwise deleted data goes to the OS trash." |
| DLD-106 | Orphan housekeeping | A | NZBFast queue rows carry no output path, and in-progress jobs write in place. An entry is also claimed if it contains a `.nzbfast.journal`, or its name equals (or is `<name>.N` of) any NZBFast queue row name (`ListScope=All`). NZBFast sidecars (`.nzbfast-trash`) are never orphans. Upstream ask U7 removes the heuristic. |
| DLD-107/108/109 | Orphan guards, staging cleanup, row retention | K | — |
| DLD-110–118 | Search queue | K | — |
| DLD-119 | HA placement | A | Add rows: "NZBFast webhook ingest → any API node → poll hint"; "`nzb_preview` → job with concurrency key `dlclient:<id>:probe` (NZBFast holds one probe daemon-wide, 25 s)". |
| DLD-120/121 | Failover and doorbell | K | — |
| DLD-122 | Events | A (minor) | Add `download.client_config_drift` (or a health issue) and `download.retry_pending`. |
| DLD-123 | Metrics | A (minor) | Poll latency and errors per client, as now. Add a webhook-hint counter and an unknown-token counter. |
| Data model `DownloadClient.kind` | Enum | A | `qbittorrent, transmission, deluge, rtorrent, nzbfast, blackhole_torrent, aria2, flood, ddl`. Settings json for nzbfast:<br>- `url`<br>- `api_key` (secret, full key)<br>- `webhook_secret` (secret, generated)<br>- `managed_config ∈ {enforce, verify, off}` (Q3)<br>- category base<br>- `remove_completed`/`remove_failed`<br>- `min_version` |
| Data model `Download` | client_ref | A | Add `client_epoch string?`: the NZBFast instance identity at submit time (DLD-N4). |
| F3 flow | "An SABnzbd download completes" | A | NZBFast. |
| F5 flow | "SABnzbd unpacks" | A | NZBFast; `client.remove` = history delete with `del_files`. |
| Traceability | "SABnzbd … `fail_message` classified" | A | Usenet: NZBFast only; typed tokens. |
| **DLD-N1** | Managed client config | N | "On connect, and on each health tick, the NZBFast adapter **MUST** read `get_config` and compare the managed keys:<br>- `auto_rename=false`, `rename_junk=false`, `rename_media_only=false`, `rename_from_nzb=false`, `identity_lookup=false`;<br>- `smart_folders=[]`, `move_completed=""`, `move_completed_cats=""`, `write_through=false`, `refeed_nzb=false`, `early_file_publish=false`;<br>- `dupe_scope=exact`, `arr_giveup_threshold=0`, `alt_auto_search=false`, `alt_auto_switch=false`, `failure_link=off`, `queue_finished_action=none`;<br>- `delete_to_trash=false`, `history_keep_count=0`, `history_keep_secs=0`, `update_checks=false`, `out_umask` per the deployment.<br>In `enforce` mode it writes the differences with `mode=config` and re-reads them. In `verify` mode it raises a typed health issue. `settings.json` beats NZBFast's CLI flags, so drift is expected after a UI edit." [OPN-new] |
| **DLD-N2** | Client-side auto-retry | N | "A `RetryPending` observation keeps the download in `downloading` with clocks frozen until `auto_retry_at + grace`. If the row is still not re-queued after that, treat it as final." Alternative: set `auto_retry_mins=0` and own retries (Q8). |
| **DLD-N3** | Duplicate hold | N | "An add reply with `held[]`, or a row with `held_for`/`labels ∋ DUPLICATE`, is `DuplicateHeld`. With the UUID marker and `dupe_scope=exact`, this only happens on a message-id twin. The download goes to `failed(duplicate_post)` without blocklist and the queue row is deleted, unless the twin is ours (then attach per EVL-091)." |
| **DLD-N4** | Instance identity | N | "The adapter **MUST** detect an NZBFast reinstall (nzo counter reset). Until upstream exposes an install id, it compares the `nzbfast` version plus the set of known `nzo_id → name` pairs. A mismatch raises `client_identity_changed` and suspends absence-based decisions for that client." |
| **DLD-N5** | Origin | N | "The adapter's User-Agent **MUST** be a non-browser product token (`bonnyread/<ver>`). bonnyread relies on NZBFast's resulting `arr:` origin behaviours: no self-hunt, and no Completed→Failed flip after we move files. This is a tested contract assumption (U8)." |

### 1.9 `docs/spec/06-import.md`

| Req | Verdict | Amendment |
|---|---|---|
| IMP-002 Payload ownership | K | — |
| IMP-008 ignore globs | A | Built-in default ignores `.nzbfast.*`, `*.nzbfast-partial`, `.nzbfast-*`. |
| IMP-009 working-folder check for disk sources only | K | Note: NZBFast download dirs are never valid disk-source inputs while a job is active (in-place writes). The watch and rescan sources **MUST NOT** include NZBFast download roots. |
| IMP-028 Aggregate sources | A (optional) | Allow client content facts (NZBFast `media`) as a low-confidence source ranked below our own probe. Purpose: an early warning in the queue UI, never a decision input. |
| IMP-044 Clean step | K | Unlinking the source, then DLD-104 history delete. Ordering is already correct. |
| IMP-049 release-source rename | K | Requires the NZBFast root on the library filesystem (IMP-090). |
| IMP-053 copy verification | A (optional) | When a `.nzbfast.manifest` is present, cross-filesystem copies **MAY** be verified against its whole-file MD5 instead of re-hashing the source. |
| IMP-089/090/091 filesystem checks | K | The per (client, root) check applies to the NZBFast download root. |

### 1.10 `docs/spec/10-identity-and-access.md` and `11-api-and-clients.md`

| Ref | Verdict | Amendment |
|---|---|---|
| IAM-003 (credentials only in headers or cookies) | A | Add an exception class, "signed inbound webhooks": for listed endpoints, a verified HMAC over the body with a per-entity secret authenticates as a system principal. That principal holds only `download_client:execute` on that one client. |
| IAM `download_client` resource | K | Add a note: the NZBFast API key is effectively root on the NZBFast host (`server_secret` reveals provider passwords; `shutdown`; script configuration). It is a write-only secret (PLT-022, API-015). |
| IAM-004 TLS verification always on | K | NZBFast defaults to plain HTTP; pinning applies when https is used. |
| API table row DLD-026 | A | Auth column: "`download_client:execute`, or a valid `X-NzbFast-Signature` for `kind=nzbfast`". |

### 1.11 `docs/spec/12-platform.md`

| Ref | Verdict | Amendment |
|---|---|---|
| PLT-117/118/120 httpx, SSRF class | K | The NZBFast client is `admin_configured` (private and loopback allowed). |
| PLT-074 catalog | A (minor) | Add the new download events if adopted (DLD-122). |
| §9 webhooks (outbound only) | A | Add a small inbound-signature verifier primitive, shared if more signed inbound sources appear. Otherwise it lives in 05 (DLD-026). |
| Rate limiter (§18) | A (minor) | Rate key `dlclient:<id>:probe` for `nzb_preview`, global scope. |

### 1.12 `docs/spec/13-deployment.md`

| Ref | Verdict | Amendment |
|---|---|---|
| DEP-001 topologies | A | Add a row "Usenet client": A = NZBFast on the same host (installed by the user, or managed; Q4); B = an NZBFast container beside bonnyread; C = a single-replica NZBFast StatefulSet with an RWO PVC for `/config` (not NFS: lock and fsync) and the shared RWX media/download volume at the identical path. |
| DEP-030/033/034 desktop service | A (flag) | NZBFast has **no Windows service mode** (per-user `nzbtray` only), a user-level LaunchAgent on macOS, and systemd on Linux. Either bonnyread supervises NZBFast as a child of its own service (managed mode), or topology A documents NZBFast as a separate user-run install (Q4). |
| DEP-042 non-root image, UID 65532 | A | The NZBFast container uses a PUID/PGID gosu entrypoint. Document `PUID=65532` (or a shared group) plus NZBFast `out_umask=002`, so bonnyread can rename and delete its output. |
| DEP-070/072 shared paths and filesystem | A | Explicitly include the NZBFast download root: same path on every bonnyread node and in the NZBFast container (or a RemotePathMapping), on the library filesystem. |
| DEP-073 health checks | K | Covers the (NZBFast root, library root) pair. |
| (new) DEP-N1 | N | Helm: an optional `nzbfast.enabled` subchart or values block (single replica, `strategy: Recreate`, RWO config PVC, media volume at the same `mountPath`, API key from a secret, `NZBFAST_APIKEY`). Default off (Q4). |

### 1.13 `docs/spec/14-roadmap.md`

| Ref | Verdict | Amendment |
|---|---|---|
| P1 Downloads row | A | "qBittorrent, Transmission, Deluge, rTorrent, **NZBFast** and torrent-blackhole adapters; NZBFast contract-test suite against pinned releases; managed NZBFast config; …". |
| (new) | N | P1 task: record NZBFast API fixtures per supported version (queue, history, dashboard, add, errors) and run them in CI. A nightly job runs against the latest NZBFast image and warns on drift. |
| Comics row "Usenet and torrent through the indexer layer" | K | — |

### 1.14 `docs/spec/15-open-items.md`

| Ref | Verdict | Amendment |
|---|---|---|
| OPN-009 superseded (Usenet cancel) | K | — |
| OPN-012 thresholds | A | Add Usenet thresholds: `unavailable` 0 s, `no_progress` 2 h. |
| OPN-015 adopt unmanaged | K | — |
| OPN-110 blocklist identity | A (optional) | Add `nzb_post_hash`. |
| New OPN-139… | N | One entry per question in §4 that the user does not decide now (the next free number in the 101–199 block is 139). |

### 1.15 Grep coverage

- 02-domain-model, 07-profiles (`usenet_delay` is protocol-level: keep), 08, 09 and 10 have no client-specific Usenet text.
- 03 and 04 mention Usenet only as a protocol (keep, except the rows above).

---

## 2. Model mapping and mismatches

### 2.1 NZBFast job state → bonnyread observation and phase

| NZBFast (source of truth) | Observation.State / detail | Download phase effect |
|---|---|---|
| add reply `nzo_ids[0]`, `held` empty | — | `submitting → downloading` (client_ref = nzo_id) |
| add reply `held ∋ id` | Paused / `DuplicateHeld{held_for}` | DLD-N3 |
| add error (`status:false`) | — | typed error. "duplicate … discarded" can only happen if `dupe_action=discard`; managed config avoids it |
| queue `Queued` (not paused) | Queued | clocks frozen |
| queue `Paused` / suspended | Paused | clocks frozen |
| queue `Paused` + `deferred` / `defer_reason` | Queued / `Deferred` | clocks frozen, then `no_progress` watchdog (policy) |
| queue `Downloading` | Downloading (`job_bps`, bytes) | clocks run |
| queue `Downloading` + outage `activity` token | Warning / `ServerOutage` | client `degraded` → Δ = 0 |
| queue `Verifying`/`Repairing`/`Extracting`/`Moving` | Checking / `PostProcessing` | not complete (DLD-036) |
| queue row `health.completable=no` or `sunk` | + `Health` | `unavailable` policy |
| history `Moving` (`move_pending`) | Checking / `PostProcessing` | not complete; managed config keeps the mover off |
| history `Completed`, clean | Completed, OutputPath = mapped `storage` | → extracting (residual archives) / processing / importing |
| history `Completed` + `password_required` | Completed / `Locked` | **new** `downloading → import_blocked(extract_password_required)`; "supply password" → `set_password` |
| history `Completed` + `unpack_blocked_by` | Completed / `UnpackBlocked` | `import_blocked(extract_unsupported)`. The residual archive **MAY** be tried with xtractr first |
| history `Failed` + `auto_retry_at` | Queued / `RetryPending{at}` | non-terminal (DLD-N2) |
| history `Failed`, `fail_kind=missing\|unrepairable\|gone\|preflight` | Failed, release FailReason | fail + blocklist + search |
| history `Failed`, `fail_kind=transport` (final) | Failed / `ClientTransient` | client retry, no blocklist |
| history `Failed`, `fail_kind=local` (for example "interrupted by a restart") | Failed / `ClientInterrupted` | client retry (`mode=retry`, same nzo_id; the journal resumes), no blocklist. **[Corrected]** `fail_kind=local` is not specifically "client-side": `fail_kind()` returns `Local` for every message it does not recognise (`nzbfast-core/src/failkind.rs:426-444`), so it also covers duplicate-`fail` filings, pre-queue rejects and restart interruptions. Sub-classify with `disk_full`, `fail_hint` and `fail_action`; an unrecognised `local` is not a release fault but also not safely retryable forever. |
| history `Failed`, `disk_full=true` | Failed / `DiskFull` | `import_blocked(disk_full)`, retry when space is freed |
| row absent from complete snapshots | — | vanished (DLD-039) |
| history delete acknowledged | — | `retention=removed` |

### 2.2 Concept mapping

| bonnyread concept | NZBFast counterpart | Fit |
|---|---|---|
| Download row created before the client call | none (NZBFast keeps its own job) | ✓ (bonnyread owns truth; NZBFast is observed) |
| Marker (idempotency) | `nzbname=<uuid>` → job `name`; empty smart dupe key | ✓ but check-then-add; no server-side idempotency (U2) |
| client_ref | `nzo_id` (stable across retry and restart; **not** across reinstall) | ⚠ DLD-N4 |
| Snapshot `Complete` | queue + history (`nzo_ids` filter bypasses paging); dashboard `events_reset` | ✓ |
| Push hint | signed webhooks, best-effort; `delivery=<boot>-<seq>` | ✓ as a hint only (DLD-007); auth mismatch (DLD-026) |
| Change feed | `mode=dashboard` revisions + a 512-entry per-boot ring | ✓ for cheap polls; ring resets on restart, so fall back to a full resync |
| Phases `downloading/extracting` | in-stream unpack inside the NZBFast job | ✓ (`extracting` becomes a rare fallback) |
| Processing hold | none needed; NZBFast scripts suppressed with `script=None` | ✓ |
| Import plan-then-execute journal | files final at the Completed point; NZBFast won't touch the dir afterwards except heal, histmigrate probes, explicit ops, or a `Payload` replace | ✓ with UUID stems (no replace collisions) and heal off |
| `client_done` move then delete | move out, then `history delete del_files=1` | ✓ needs `delete_to_trash=false`, and arr origin so no "files gone" flip |
| One download → many slots | one NZBFast job; the importer fans out | ✓ no client impact |
| Multi-title packs (EVL-092) | message-id twin check holds or fails the second add | ✗ needs a cross-title attach (same issue as torrents) |
| Time-based policies | one active job at a time; `job_bps` only on the live row; queued rows have no ETA | ⚠ `slow_eta` is meaningful only for the live row; clocks frozen for queued rows (already specified) |
| Superseded cancel | `queue delete del_files` (Trash unless disabled); undo token irrelevant | ✓ |
| Blocklist identity | `(indexer, guid)`; NZBFast knows post identity (message-ids) | ✓ optional `nzb_post_hash` improvement |
| Typed failures (D19/A10) | `fail_kind`/`fail_hint`/`fail_action` stable tokens (tested upstream) | ✓ better than SAB text. But upstream derives `fail_kind` from English message prefixes internally, so a new failure may map to an unexpected kind |
| Retention axis | active → removed | ✓ |
| Orphan housekeeping | no incomplete dir; queue rows lack out_dir | ✗ DLD-106 heuristic or U7 |
| HA (active-active) | single process, `serve.lock` (silently skipped on NFS); 8 HTTP workers | ⚠ SPOF by design; bonnyread polls from one node at a time (concurrency key), so load is not an issue |
| Rate limits | 8 workers; per-IP bad-key ladder (behind a proxy all clients share the IP); `nzb_preview` one at a time, 25 s | ⚠ single-flight the probe; never retry auth failures in a loop |
| API stability | none (no version, no OpenAPI); only `playback` contract v1 is frozen; SAB shapes de-facto stable | ✗ biggest risk; pin plus contract tests (Q6, U1) |
| Licence | GPL-3.0-or-later; HTTP integration is aggregation | ✓. Co-shipping the binary means GPL compliance for that binary; FFI linking is ruled out |

### 2.3 Mismatches the user listed, with disposition

| Mismatch | Impact | Disposition |
|---|---|---|
| No incomplete dir | Imports, scans and orphan housekeeping could touch in-progress files | DLD-036 (history-only completion), IMP-009 note (no watch or rescan on the NZBFast root), DLD-106 claim heuristic, U7 |
| Completed but password-locked | Would import a packed archive, or fail wrongly | DLD-036 + new DLD-042 edge + `PasswordSetter` |
| Dupe pausing | Upgrades silently held at priority −3 | UUID `nzbname` + `dupe_scope=exact` (managed) + DLD-N3; message-id twins still collide |
| Auto-retry under the same id | Plain `Failed` looks final, so a false blocklist | DLD-N2 (or `auto_retry_mins=0`, Q8) |
| Mover after history | `job.completed` fires before the move; `Moving` status | Managed config keeps `move_completed` empty; DLD-036 excludes `Moving`/`move_pending` |
| No client-supplied id / idempotency | Duplicate adds after a timeout | Marker check-then-add under a concurrency key (DLD-014); U2 |
| Event ring resets on restart | Missed events | Events are hints only; full resync on `events_reset` or a new boot epoch (DLD-020) |
| Webhooks best-effort | Missed pushes | Polling stays the truth (DLD-007, DLD-035) |
| Webhook auth (not in the user's list) | Cannot present a bonnyread credential | DLD-026 + IAM-003 amendment, or poll-only (Q2) |
| Single-instance SPOF vs bonnyread HA | Usenet stops when NZBFast is down | `ClientUnavailable` hold (EVL-096), `degraded` clocks, health issue; documented topology C constraint; multiple instances via client selection (Q5) |
| API instability / no versioning | Silent breakage on a weekly release | Min-version pin, tested range, contract fixtures, nightly drift job, unknown-token counters (Q6, U1) |
| GPL-3 vs AGPL | None over HTTP | D5 note; managed/bundled mode needs a GPL source offer (Q4) |
| Reinstall resets nzo_id (additional) | `client_ref` collisions | DLD-034 marker-first + DLD-N4; U4 |
| Global settings, not per job (additional) | bonnyread must change the settings of a user's whole NZBFast | DLD-N1 `managed_config` modes (Q3); U6 |
| Origin inferred from User-Agent (additional) | bonnyread depends on undocumented `arr:` behaviours | DLD-N5; U8 |
| `delete_to_trash` default on macOS/Windows (additional) | "remove_data" does not free disk | DLD-104 managed key |
| No Windows service (additional) | Clashes with desktop topology A | DEP-030 flag; Q4 |

---

## 3. Torrent side and the client abstraction

- **The torrent adapters are not affected.** qBittorrent (`autobrr/go-qbittorrent`), Transmission (`hekmon/transmissionrpc/v3`), Deluge (`autobrr/go-deluge`), rTorrent (`autobrr/go-rtorrent`) and the torrent blackhole are unchanged. So are their Caps (tracker status, swarm counts, file selection, seed limits) and the seeding manager. No autobrr code serves Usenet today (SAB and NZBGet were planned as native small clients), so dropping them removes nothing from the dependency graph.
- **Keep the internal `Client` interface (DLD-017).** It still has 5+ torrent implementations, the in-process DDL downloader (P3) and aria2/Flood later. The policy evaluator, snapshot guard, vanished logic, submit and reconcile flow and HA placement are all written against it. Special-casing Usenet in core code would duplicate that machinery.
- **What changes is where the richness lives:**
  - The core interface stays minimal (`Add`/`List`/`Remove`/`Health`).
  - NZBFast's extras become optional capability interfaces (`PasswordSetter`, `Retrier`, `AvailabilityProber`, `ManagedConfig`, `ChangeFeed`, `EventVerifier`).
  - They also become **typed, client-neutral** Observation fields (`RetryPending`, `Locked`, `UnpackBlocked`, `DuplicateHeld`, `Health`, `ContentFacts`). That lets the pure policy function and the phase machine use them without knowing about NZBFast.
  - Rule of thumb: nothing outside `internal/download/clients/nzbfast` may reference an NZBFast mode name or token.
- **Remove dead generality.** Drop marker kind `pp_param`, the Usenet blackhole kind, and the text classifier for Usenet (DLD-005). `Caps.Unpacks` is kept (NZBFast = true) because DLD-068 still uses it.
- **One Usenet implementation is fine for the interface. The risk is the opposite:** fitting NZBFast into SAB-shaped abstractions and losing its typed data. Build the adapter on native keys, not on the SAB facade semantics. That is what "tighter integration" means in practice.

---

## 4. Open questions for the user

| # | Question | Options | Recommendation |
|---|---|---|---|
| Q1 | Submission by URL or by upload | (a) `addfile` multipart with bytes fetched by acquisition; (b) `addurl`, where NZBFast fetches synchronously and reads `X-DNZB-Failure`; (c) NZBGet `append` base64 (for `PPParameters`) | **(a).** ACQ-129 requires bonnyread to fetch authenticated URLs and never hand them to a client. It also keeps indexer API keys out of NZBFast. (c) uses the facade we are dropping. |
| Q2 | Webhooks vs polling | (a) poll only (revisioned dashboard, 5 s fast); (b) poll plus signed NZBFast webhooks as hints (needs the DLD-026 and IAM-003 amendments and a per-client secret that bonnyread writes into NZBFast `notify_targets`) | (b) if the IAM exception is acceptable; otherwise (a). The latency gain is small, because 5 s polls of the revisioned feed are cheap. |
| Q3 | Should bonnyread configure NZBFast settings on connect? | `enforce` (write the managed keys), `verify` (health issue only), `off` | **Default `verify`, with a one-click "apply recommended settings".** Default `enforce` when bonnyread manages the instance (Q4). The settings are global, so enforcing silently changes behaviour for the user's non-bonnyread downloads. |
| Q4 | Who runs NZBFast? | (a) always user-installed, external; (b) optional managed mode: bonnyread co-installs or supervises the binary (desktop), or a Helm subchart (C); (c) mandatory managed mode | **(a) for P1, with (b) as an option in the Helm chart only.** The desktop managed mode is blocked by NZBFast's lack of a Windows service, the GPL source-offer duty and the weekly release cadence. |
| Q5 | Multiple NZBFast instances | allow N `kind=nzbfast` rows (client selection by tags, priority and round-robin), or exactly one | Allow N (it costs nothing: the ids are per client row), but document one as the norm. |
| Q6 | Minimum version pinning | a hard floor (refuse below), a tested range (warn above), or none | **Hard floor plus a tested range.** Below the floor the client is unavailable; above the tested maximum is a health warning. Contract fixtures are recorded per release, and a nightly job runs against `latest`. |
| Q7 | Pre-grab availability check (`nzb_preview`) | none; at submit (one at a time, 25 s, cached); in evaluation for interactive search only | At submit, **opt-in**, only for the top candidate, and bounded (timeout → proceed). Evaluation stays I/O-free (EVL-002). |
| Q8 | Who owns the automatic retry? | NZBFast (one retry after `auto_retry_mins`, journal resume) or bonnyread (`auto_retry_mins=0` plus `Retrier`) | **NZBFast owns transient retries.** Its journal resume is cheaper than a re-grab, and bonnyread models `RetryPending`. |
| Q9 | Encrypted or locked Usenet default | DLD-055 "Encrypted → fail + blocklist" vs DLD-073 "password required → needs_user" | For NZBFast, password-locked → `import_blocked(extract_password_required)` with a supply-password action. Fail and blocklist only after `fail_after_seconds`, or when NZBFast reports the password was refused. |
| Q10 | Priority mapping | constant Normal, or source-based (interactive/user → High; backlog → Low; redownload → Normal) | Source-based. NZBFast downloads one job at a time, so ordering matters. |
| Q11 | Multi-title packs (EVL-092) | one Download with cross-Title targets, or attach on the same release identity | Attach on the same release identity across Titles. The current wording breaks on NZBFast (message-id twin) and on qBittorrent (one hash). |
| Q12 | Use NZBFast extras | media facts in the queue UI; `.nzbfast.manifest` for copy verification; `/stream` preview; retention insurance (pre-bank upgrades) | P1: media facts (advisory) only. The rest later, and none may drive decisions. |
| Q13 | Upstream engagement | file the requests in U1–U10 now, or wait | File them now. Design so each has a workaround (listed). |

### 4.1 Proposed upstream feature requests to NZBFast

| # | Request | Why | Workaround until then |
|---|---|---|---|
| U1 | A versioned native API contract (`/api/v2` or `mode=…&contract=N`), in the manner of `playback` contract v1: "keys may be added; existing keys keep name, type and meaning". Ideally an OpenAPI or JSON Schema. | Weekly releases; native keys have no promise | Pin the version plus contract fixtures |
| U2 | A client-supplied job id or idempotency key on `addfile` (`client_id=<uuid>`): a second add with the same key returns the existing `nzo_id` | Crash-safe submit without check-then-add | `nzbname=<uuid>` plus a lookup |
| U3 | Opaque client tags/metadata on SAB-surface adds (echoed on queue, history and events), not only NZBGet `PPParameters` on the base64 path | Correlation without overloading the name | Name as the marker |
| U4 | A stable install/instance UUID in `mode=version` and on events | Detect reinstall (nzo counter reset); multi-instance keys | Heuristic (DLD-N4) |
| U5 | A persistent event cursor (the ring survives restart, or `seq` is monotonic across boots with an epoch), plus a long-poll `events` wait | Missed events after a restart | Full resync |
| U6 | Per-job overrides on add: `rename=off`, `dupe=off\|exact`, `auto_retry=off`, `cleanup=off`, `identity_lookup=off`, or one `managed=1` flag meaning "an external manager owns naming, dupes and retries for this job" | Avoid changing global settings on a shared instance | Global managed config (DLD-N1) |
| U7 | Output directory on queue rows (`storage`/`out_dir`) and on `job.added`/`job.completed` events | Orphan housekeeping; path known before completion | `.nzbfast.journal` / name heuristic |
| U8 | An explicit `origin` (or `client`) param on add instead of User-Agent inference, with documented semantics for "manager-owned" jobs (no hunt, no storage-deleted flip) | We depend on undocumented behaviour | Stable UA (DLD-N5) |
| U9 | An output file manifest API: `mode=get_outputs&value=<nzo_id>` returning final extracted files (relative path, size, MD5 from the settle manifest) | Import without walking; verification | Walk the dir; read `.nzbfast.manifest` |
| U10 | A distinct terminal-state vocabulary: `Completed` vs `CompletedLocked`/`Blocked`, and `Failed` vs `FailedRetryPending`, as typed fields independent of the SAB word; typed `FailCode` for all failure classes (not message prefixes) | Removes the multi-field completion rule | DLD-036 rule |
| U11 (nice) | An auth header option for lifecycle webhooks (for example `Authorization: Bearer <token>` per target) | Lets bonnyread authenticate a push with a normal API key | HMAC verifier (DLD-026) |
| U12 (nice) | A `dupe_ok=1` honoured on `addfile`/`addurl` for full-key callers | Explicit bypass for manager-chosen upgrades | UUID name + exact scope |

---

## 5. Sketch: decision D21 (for `docs/decisions.md`)

> **D21. Usenet download client: NZBFast only.** *Status: Decided (2026-09-29).* (Recorded in `docs/decisions.md` as **Proposed**, awaiting the user's review.)
> - bonnyread supports exactly one Usenet download client: **NZBFast** (≥ the pinned minimum version), through its native `/api?mode=` JSON (native keys and modes, not the SABnzbd XML or NZBGet JSON-RPC facades).
> - SABnzbd, NZBGet, NzbVortex, Pneumatic and the Usenet blackhole are **not supported**.
> - Torrent clients, the torrent blackhole and the DDL downloader are unaffected.
> - bonnyread submits NZB **bytes** (`addfile`) with its Download UUID as the job name.
> - It treats NZBFast as an observed system: the history row plus the completion rule decide; webhooks are hints only.
> - It maps NZBFast's stable failure tokens to typed reasons (no text matching).
> - It verifies, or optionally enforces, a set of NZBFast settings that would otherwise rename, hold, move or hunt bonnyread's jobs.
> - NZBFast is a single stateful process outside bonnyread's HA, so one instance is a Usenet SPOF.
> - Integration is over HTTP only: GPL-3.0-or-later NZBFast and AGPL-3.0 bonnyread are separate programs. Linking `nzbfast-ffi` is ruled out.
> - Amends D14 (external clients are outside HA) and the design docs' client lists. Open points: Q1–Q13 (OPN-139 onward).
