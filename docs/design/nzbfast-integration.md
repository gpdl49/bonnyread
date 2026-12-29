# Design: NZBFast integration (the only Usenet download client)

Scope: how bonnyread drives **NZBFast** as its one and only Usenet download client. It covers what bonnyread sends, what it reads, when a Usenet download counts as finished, how NZBFast's failure data maps to bonnyread's download phases, which NZBFast settings bonnyread depends on, and how the pairing is deployed, secured, versioned and licensed. It does not replace [downloads.md](downloads.md); it specialises that design's download-client abstraction (§3.3) for Usenet. Use [the downloads specification](../spec/05-downloads.md) for normative behavior.

Status: **integration proposal; the client has shipped for v1.11.0** (`internal/domain/downloads/nzbfast`). D21 approves NZBFast as the sole Usenet client. The first deployment targets v1.11.0. This document was drafted against v1.7.1. The [audit](../audit/findings.md) and DLD-014/DLD-036 supersede its assumptions about replaying an uncertain add, duplicate handling and import eligibility. Section 16 retains the wider integration options.

Binding decisions used here: D5 (AGPL-3.0), D7 (no compatibility façades), D14/D20 (HA model: schedule rows claimed with `SKIP LOCKED`, leases only for long-lived connections), D16 (secrets in the database), D19 (redesign from outcomes), D21 (NZBFast only).

Evidence:
- [analysis/nzbfast.md](../analysis/nzbfast.md) (NZBFast 1.7.1 @ `370da77`) is the authoritative description of NZBFast. Its §11 predates D21: it assumes a SAB-generic adapter and suggests keeping a switch to real SABnzbd open. This design replaces that stance.
- Four review notes in [analysis/nzbfast-reviews/](../analysis/nzbfast-reviews/): [sonarr-radarr.md](../analysis/nzbfast-reviews/sonarr-radarr.md), [lidarr-bookshelf-whisparr.md](../analysis/nzbfast-reviews/lidarr-bookshelf-whisparr.md), [ecosystem.md](../analysis/nzbfast-reviews/ecosystem.md) and [spec-impact.md](../analysis/nzbfast-reviews/spec-impact.md) (the requirement-by-requirement inventory).

NZBFast paths are relative to `submodules/nzbfast/crates/`. Spec requirement ids (DLD-, IMP-, ACQ-, EVL-, IAM-) refer to the current `docs/spec/*` text.

---

## 1. Scope and decision summary

**What changes.** bonnyread previously planned SABnzbd, NZBGet and a Usenet blackhole. Under D21 it supports exactly one Usenet client, NZBFast, and it integrates more tightly than NZBFast's SABnzbd-compatible API allows the *arrs to:

| # | Decision in this design | Section |
|---|---|---|
| 1 | Usenet = NZBFast only, at or above a pinned minimum version. No SABnzbd, NZBGet, NzbVortex, Pneumatic, Usenet blackhole or Synology Download Station (Usenet). NZBFast's SABnzbd XML and NZBGet JSON-RPC façades are never used as the contract. | §2, §11 |
| 2 | bonnyread fetches the NZB itself and uploads the bytes with `mode=addfile`. The job name (`nzbname`) is the Download UUID, which serves as the marker. | §3 |
| 3 | Polling the revisioned `mode=dashboard` feed plus `history&nzo_ids=` is the source of truth. Signed webhooks, if enabled, only trigger an earlier poll. | §4 |
| 4 | A Usenet download is complete only when a strict multi-field predicate on the history row holds. Locked and unpack-blocked completions go to `import_blocked`, not `failed`. | §5 |
| 5 | Failures are classified from NZBFast's tokens (`fail_kind`, `fail_hint`, `fail_action`, `disk_full`, `auto_retry_at`), never from `fail_message`. Only release faults blocklist. | §5.4 |
| 6 | bonnyread verifies a set of NZBFast settings, and enforces them on request. Drift in the settings that affect import safety blocks new submissions to that client. | §6 |
| 7 | NZBFast's second acquisition brain (hunt, spares, watchlist, RSS, indexer, give-up breaker, FailureLink) stays off. bonnyread owns search, retry policy, blocklist, naming and import. | §7 |
| 8 | NZBFast runs outside bonnyread's HA as a single stateful process per client row. It is a Usenet single point of failure, and this is documented rather than engineered away. | §9 |
| 9 | Integration is over HTTP only. NZBFast is GPL-3.0-or-later, and linking its crates or `nzbfast-ffi` is ruled out. | §12 |
| 10 | The internal `Client` interface stays, for the torrent clients and DDL. NZBFast adds optional capability interfaces and client-neutral observation fields. | §13 |

**What does not change.** The Download row, its phase and retention axes, markers, snapshots, the pure policy evaluator, the reason policy, the import journal, multi-slot targets, the torrent adapters, the torrent blackhole and the DDL downloader. D20 is untouched.

---

## 2. Integration surface

NZBFast serves one `/api?mode=` endpoint for SAB-shaped modes and its own modes alike (analysis §5). SAB-shaped rows carry additive keys that the *arrs discard. bonnyread reads those keys, uses a handful of native modes, and ignores everything else.

### 2.1 Modes bonnyread uses

| Mode | Purpose | Notes |
|---|---|---|
| `version` | Liveness, version gate | Read the `nzbfast` field (for example `1.7.1`), never `version` (a spoofed SAB `4.5.0`). Keyless, so it cannot prove the key works. |
| `get_config` | Managed-settings check (§6), server retention (EVL-056), output root | Read the `nzbfast{}` block. **Never** trust the SAB stubs (`sorters`, `enable_tv_sorting`, `pre_check`, `history_retention_option`): they report "off / keep all" whatever the real settings are (`nzbfast-api/src/api/config.rs:510-522`). |
| `config&name=<k>&value=<v>` | Apply a managed setting | One setting per call. The reply carries `live`/`saved`/`warning`. Re-read with `get_config` afterwards. |
| `addfile` (multipart) | Submit | §3. |
| `dashboard&queue_rev=&history_rev=&events=<seq>` | Cheap change poll | §4.1. Documented upstream as dashboard-only (a risk, §15). |
| `queue` (with `nzo_ids=` or `search=`) | Queue rows | Slot extras: `origin`, `activity`, `labels`, `held_for`, `deferred`/`defer_reason`, `health{}`, `media`, `job_bps`, `mb`/`mbleft`. |
| `history` (with `nzo_ids=`, POSTed form) | Terminal rows | `nzo_ids` bypasses the 500-row default page. Keys: `status`, `storage`, `fail_kind`, `fail_hint`, `fail_action`, `disk_full`, `auto_retry_at`, `auto_retry_why`, `retries`, `password_required`, `unpack_blocked_by`, `move_pending`, `archive_shape`, `media`. |
| `queue&name=delete&value=<id>&del_files=1` | Cancel a superseded or policy-failed active job | |
| `queue&name=pause\|resume\|priority` | User actions and priority changes | `stop` has no NZBFast equivalent (§13). |
| `history&name=delete&value=<id>&del_files=1` | Remove after import or failure | Requires `delete_to_trash=false` (§6). |
| `retry&value=<id>` | Client-side retry under the same `nzo_id` (journal resume) | §5.4. |
| `set_password&value=<id>&password=…` | Unlock a `password_required` job; re-runs finalize | §5.3. |
| `warnings`, `status` | Health (§11.4) | Relay `warnings[]` verbatim. |
| `nzb_preview` (POST NZB) | Optional pre-submit availability probe | Opt-in (Q7). One probe daemon-wide, 25 s ceiling, refuses while any download is active (`nzbfast-daemon/src/postprobe.rs:168-170`), 8 articles sampled (16 on large jobs, `nzbfast-core/src/health.rs:43-46`). |

### 2.2 Settings and fields bonnyread reads but never writes

`servers[].retention_days` and `enabled` (EVL-056 retention derivation), `misc.complete_dir`/`out_dir` and `categories[].dir` (path checks), `nzbfast.pending` (restart-bound settings), `warnings`, per-row `media`, `health`, `pause_cost`.

### 2.3 Never used

| Surface | Why |
|---|---|
| `addurl`, `addnzblnk`, `/watch`, watch folder | ACQ-129: bonnyread fetches authenticated URLs itself. `addurl` fetches synchronously in an HTTP worker, hides indexer `429`/`Retry-After` from bonnyread's backoff, and would hand indexer API keys to NZBFast. |
| NZBGet JSON-RPC (`/jsonrpc`, `append` with `PPParameters`) | Façade (D7, D21). Its `PPParameters` correlation works only on the base64 path. |
| `output=xml`, SAB status-word-only mapping | SAB-facade semantics lose the typed data. |
| `server_secret`, `backup_export`/`backup_import`, `apikey_show`/`apikey_new`/`nzbkey_new`, `import_probe`/`import_apply`, `fs_list`/`fs_mkdir`, `restart_daemon`, `shutdown`, `update_check` | Root-level operations bonnyread has no reason to perform (§10). The adapter's mode allowlist excludes them. |
| `indexer_search`/`indexer_grab`, `/newznab/api`, `/getnzb` as a client surface | Second acquisition engine (§7). The built-in indexer may be added as an ordinary Newznab indexer if the user enables it (§7). |
| `/stream`, `/m3u`, `/preview/*`, `playback`, `stream_token`, library mode (`library_cats`) | Not in scope for P1 (Q12). Library mode must never cover bonnyread categories (§6). |
| `get_files` | Lists the NZB's **input** files for **queued** jobs only; history rows return `unknown nzo_id` (`nzbfast-api/src/api/queue/files.rs`). bonnyread parses its own copy of the NZB and walks `storage` after completion. |
| Pre-queue, post-processing and queue-finished scripts | bonnyread passes `script=None` and requires the global `pre_queue_script` to be empty (§6). The processing hold (DLD-075–081) is bonnyread's own. |
| `mode=restart` | A no-op SAB shim. |

---

## 3. Submission

The `download.submit` job (DLD-013) runs under the `download:<id>` concurrency key. For NZBFast it does the following.

1. **Fetch the bytes.** Acquisition's `Fetch` (ACQ-126/129) downloads the NZB through the indexer's HTTP client: budget ticket, rate limit, payload cache (ACQ-134), validation (ACQ-131). New for Usenet: `Fetch` captures the `X-DNZB-*` response headers (`Failure`, `Category`, `Name`, `Password`, `MoreInfo`) and stores them on the Download. bonnyread uses `X-DNZB-Failure` itself to report dead posts, because NZBFast's FailureLink only works on its own URL fetches (ecosystem review G1).
2. **Derive identities.** `nzb_sha256` of the bytes, and optionally `nzb_post_hash`, a hash of the sorted message-id set. The second one catches the same post re-listed on another indexer (EVL-058/DLD-090, optional).
3. **Optional availability probe** (Q7, opt-in). Call `nzb_preview` with the same bytes, so no extra indexer grab is spent. `checked && completable=no` fails the Download as `grab_unavailable` (DLD-015): blocklist, then next candidate. `busy`, `downloading`, `offline` and timeouts count as unknown, and the submit proceeds. Verdicts are cached per `(indexer, guid)` for 1 h. The probe is single-flight per client (`dlclient:<id>:probe`).
4. **Idempotency check.** Look for the marker: `queue&search=<uuid>` and `history&search=<uuid>`, then compare `name == <uuid>` exactly. If it is found, record `client_ref` and skip the add. NZBFast has no idempotency key (U2), so this check-then-add is what prevents a double add after a lost reply.
5. **Add.** `POST /api?mode=addfile` (multipart), with the key in `X-Api-Key` and `User-Agent: bonnyread/<version>`:

   | Field | Value | Why |
   |---|---|---|
   | file part | the NZB bytes, filename `<uuid>.nzb` | |
   | `nzbname` | the Download UUID (lowercase, hyphenated) | Marker. Echoed as history/queue `name`, and becomes the job folder `<out_root>/<cat dir>/<uuid>`. A UUID yields no useful smart dupe key, and never collides with an earlier "Payload" folder, so publish-over-previous (`replaces`) cannot trigger. |
   | `cat` | `bonnyread-<kind>` (§3.1) | Always explicit: an empty `cat` makes NZBFast infer one from NZB meta or newsgroups. |
   | `priority` | §3.2 | Never `2` (Force bypasses pause and quota), never `-2` (paused) in P1. |
   | `pp` | `3` | Repair, unpack and delete. It is recorded and echoed only. |
   | `script` | `None` | No NZBFast post-processing script touches bonnyread's files. |
   | `password` | release or indexer password, if known | From `X-DNZB-Password`, the indexer's configured password, or the release. `{{password}}` in the name is not used, because the name is the UUID. |

6. **Handle the reply.** NZBFast answers errors with HTTP 200 and `{"status":false,"error":…}`, so `status` is checked on every call.

   | Reply | Result |
   |---|---|
   | HTTP 403 (`API Key Required`/`Incorrect`) | `ClientUnavailable(auth)`. Health error. No retry loop, because the bad-key ladder returns 429 after 10 failures in 60 s. |
   | `status:false` | `Rejected` with the error text kept for display only. Submit falls back to the next client (DLD-023), else the download goes back to acquisition as `Pending(ClientUnavailable)`. |
   | `status:true`, `held:[]` | `client_ref = nzo_ids[0]`, `client_epoch` recorded (§4.4), `submitting → downloading`. |
   | `status:true`, `held:[id]` | Duplicate hold: §3.3. |
   | Timeout or transport error | Unknown outcome. The job retries **step 4 first**, so a job NZBFast accepted is found by its marker rather than added twice. |

### 3.1 Categories

One category per media kind, following DLD-022 (`bonnyread[-kind]`):

`bonnyread-tv`, `bonnyread-movies`, `bonnyread-music`, `bonnyread-ebook`, `bonnyread-audiobook`, `bonnyread-comics`, `bonnyread-adult`.

- NZBFast auto-registers a category on first add. bonnyread nevertheless writes `categories` and `cat_meta` for these on connect: dir = the category name, priority `-100` (take the add's value), script `None`, no `nzb_name`. That keeps the folders predictable.
- Separate ebook and audiobook categories keep their folders apart. They do not affect dupe detection (NZBFast's smart key ignores category); the UUID name handles that (§8).
- A Smart Folder rule can override an explicit `cat=` (`nzbfast-daemon/src/daemon_enqueue.rs:1051-1054`). §6 therefore treats any Smart Folder rule that matches bonnyread's jobs as safety drift.
- Identity never depends on the category (I1). Tracking is by marker and `nzo_id`, so a job whose category was changed stays tracked.

### 3.2 Priority (Q10)

NZBFast downloads **one job at a time**, in priority order, then FIFO (`nzbfast-daemon/src/daemon.rs:2676`). A 60 GB remux therefore blocks every small grab behind it. Proposed mapping: a per-kind baseline, adjusted by source, clamped to `-1…1`:

| Kind | Baseline | | Source | Adjustment |
|---|---|---|---|---|
| ebook, music, comics | 1 (High) | | interactive or user request | +1 |
| tv, movies, audiobook | 0 (Normal) | | new release ("recent": aired or released in the last 14 days) | +1 |
| adult | -1 (Low) | | backlog, upgrade, or cutoff search | -1 |
| | | | redownload | 0 |

Priority can be changed later with `queue&name=priority`, which is the same mechanism a "move to top" user action uses.

### 3.3 Duplicate handling

NZBFast's dupe check cannot be turned off (`dupe_action` ∈ `pause|discard|fail`). It has two arms (analysis §3):
- A **name arm**, using a smart key (title plus episode, date or year), or the exact name when `dupe_scope=exact`. It scans the queue and Completed history across all categories. The UUID name together with `dupe_scope=exact` neutralises this arm: the exact key is the UUID itself.
- A **same-post arm** (`dupe_post_collision`), which matches message-id sets against **queue** rows only. It still fires when the same NZB is submitted twice while the first copy is queued. Two bonnyread Downloads for one release (EVL-092 multi-title packs, Q11) would trigger it, as would a copy the user added by hand.

bonnyread keeps `dupe_action=pause`, NZBFast's default, and reads the typed `held[]` key. The *arr reviews suggested `fail`; that is rejected. With `fail`, the duplicate is filed to history with a message that `fail_kind()` maps to the catch-all `local`, so it could only be recognised by matching text (`nzbfast-daemon/src/daemon_enqueue.rs:622-645`, `nzbfast-core/src/failkind.rs:426-444`).

When `held` contains the new id (the row is paused at priority -3, with `held_for=<other nzo_id>` and label `DUPLICATE`):
- **If `held_for` is a bonnyread Download** (its name is a known UUID), the new Download attaches to it: targets are merged per EVL-091 (extended across Titles, Q11), the held row is deleted, and the new Download becomes `abandoned(attached)`.
- **Otherwise** the held row is deleted and the Download fails as `duplicate_post`, with **no blocklist** (the release is fine). The user sees "already downloading in NZBFast outside bonnyread" and can adopt the other job (DLD-038).

`dupe_ok=1` exists only on `addnzblnk` and the indexer grab paths, not on `addfile` (U12).

---

## 4. Observation

### 4.1 Polling is the truth

There is one schedule row per NZBFast client, with concurrency key `dlclient:<id>` (ARC-032/033, D20 A1). Any node may run it, and no lease is needed, because NZBFast has no long-lived connection (ARC-034). Adaptive intervals are unchanged from DLD-035: fast at 5 s while there are non-terminal downloads or a UI is watching, slow at 60 s otherwise.

Each tick:
1. `dashboard&queue_rev=<r1>&history_rev=<r2>&events=<seq>`. Unchanged blocks come back `null`, so an idle client costs one small response. The reply's `events[]` are read only as hints (they say which ids changed).
2. If the queue block changed, or tracked ids are in the queue: `queue&nzo_ids=<tracked>`.
3. If the history block changed, or a tracked id has left the queue: `history&nzo_ids=<tracked>` as a POSTed form (long id lists would otherwise hit URL limits).
4. Build the `Snapshot`. It is **Complete** only when (a) both queue and history answered, (b) history was fetched with `nzo_ids=` for every tracked ref, or fully paged, and (c) no `events_reset` or boot change is pending (§4.3). Absence-based decisions (vanished, DLD-039) are taken only on complete snapshots.
5. Also each tick, `ListScope=All` of queue names in bonnyread categories (paged). It feeds DLD-037 (unmanaged items) and the orphan-housekeeping claim (§5.5).

### 4.2 Webhooks are hints (Q2)

NZBFast can POST lifecycle events to a `notify_targets` entry of kind `webhook`, signed with `X-NzbFast-Signature: sha256=<HMAC-SHA256(secret, body)>`, plus `X-NzbFast-Event` and `X-NzbFast-Delivery` (`nzbfast-core/src/notify.rs:131-148`, `nzbfast-daemon/src/hooks.rs`). Delivery is best-effort:
- There are three transport retries, then the event is dropped.
- A per-target backlog of 512 drops the oldest entry on overflow.
- Any non-2xx HTTP status is terminal.
- `job.completed` fires at park time, carries no path in the common case and no `unpack_blocked_by`.

If enabled (Q2), bonnyread:
- generates a per-client `webhook_secret`, stores it as a secret (D16), and writes one target: kind `webhook`, URL `…/api/v1/download-clients/{id}/notify`, events `job.*` plus `disk.low`, `quota.reached` and `storage.slow`, and the secret;
- merges its target into the user's `notify_targets` array by URL, leaving other entries untouched. `get_config` masks secrets as `has_secret`, and a blank secret on save keeps the stored one;
- on receipt, verifies the HMAC over the raw body in constant time, deduplicates by `X-NzbFast-Delivery`, and enqueues an immediate poll (with the 2 s debounce). The body is never trusted for state (DLD-007).

The HMAC carries no timestamp, so a captured request can be replayed. That is harmless, because a verified request can only cause a poll (§10.3).

### 4.3 Reconciliation after a restart or reinstall

| Event | Detection | Handling |
|---|---|---|
| bonnyread restart | — | Nothing is cached in memory. `submitting` rows re-run the marker search (§3 step 4). All others resume polling. |
| NZBFast restart | The boot prefix of `delivery`/event `seq` changes, or `events_reset=true`, or `mode=version` uptime drops | Full resync: `queue` plus `history&nzo_ids=<all tracked>`. On restart NZBFast restores `Downloading`/`Finishing` rows as `Queued`, and a job that was mid-post-processing becomes `Failed` (`local`, "post-processing was interrupted by a restart…", files left on disk). That failure is handled by §5.4 (client retry, no blocklist). |
| NZBFast reinstall or spool wipe | The `nzo_id` counter restarts at 1 (it is per install). §4.4 | `client_identity_changed`: absence-based decisions for that client are suspended, every tracked row is re-found by marker, and the user is told. |
| NZBFast history pruned (`history_keep_*` > 0) | A tracked ref is missing from complete snapshots | Vanished (DLD-039). Prevented by §6 (`history_keep_count=0`, `history_keep_secs=0`). |

### 4.4 Identity matching order

`nzo_id` (`SABnzbd_nzo_nzbfast{N}`) is stable across `retry` and restart, but not across a reinstall. Ids are also prefix-ambiguous (`…1` is a prefix of `…12`), so every comparison is exact.

1. **Marker first.** A row whose `name` equals a Download UUID belongs to that Download, whatever its `nzo_id`. If the `nzo_id` differs from the stored `client_ref`, the ref is updated and an event is logged.
2. **`(client_id, client_ref)` second**, and only when the row's `name` also equals the marker. A ref hit with a different name is a foreign item (DLD-034 amendment), which means the instance was reinstalled.
3. **Anything else** in a `bonnyread-*` category is `unmanaged` (DLD-037). Rows in other categories are ignored except for the orphan claim (§5.5).

`client_epoch` on the Download is a fingerprint of the instance at submit time. NZBFast exposes no install UUID (U4), so today it is `{config dir hash from the client row, first-seen nzbfast version, lowest tracked nzo_id seen}`. The reinstall check on connect samples up to 20 known `(nzo_id, name)` pairs. Any pair whose `nzo_id` now carries another name trips `client_identity_changed`.

### 4.5 Origin

NZBFast infers the job origin from the User-Agent (`nzbfast-daemon/src/origin.rs:147-176`). `bonnyread/<ver>` becomes `arr:bonnyread`, and bonnyread relies on two undocumented `arr:` behaviours:
- no hunt, spares or `alt_offer.search`, because "the *arr owns the retry";
- no "storage deleted" flip from Completed to Failed after bonnyread moves the files away (`nzbfast-daemon/src/history.rs:882-890`).

Both are pinned by contract tests (§11). U8 asks upstream to make origin an explicit parameter.

---

## 5. Completion, import safety and state mapping

### 5.1 The completion rule

NZBFast has no incomplete folder. Files are preallocated and written at `<out_root>/<cat>/<uuid>/` from the first article, so **the presence of a folder or file proves nothing**. A Usenet download is complete, meaning the files are final and bonnyread may import them, only when **all** of these hold for the row found by §4.4:

1. It is a **history** row (never a queue row; queue `Verifying`/`Repairing`/`Extracting`/`Moving` are still busy), with SAB `status == "Completed"`.
2. `move_pending == false`. `Moving` means NZBFast's mover still owes a move; §6 keeps the mover off.
3. `password_required == false`. A locked job finishes as `Completed` with the archive still packed (`nzbfast-daemon/src/job.rs:1640-1652`).
4. `unpack_blocked_by == ""`. This field is also set when the `finalizing` persistence write failed and post-processing was skipped (`job.rs:1545-1553`).

A `Failed` row with a non-null `auto_retry_at` is **not terminal** (§5.4).

(An earlier draft also listed "`finalizing` absent". History rows do not expose it, and post-processing finishes before park, so the clause was dropped.)

Once the rule holds, NZBFast does not touch the folder again except on explicit delete, recategorise, unlock or heal. UUID stems rule out the `Payload` replace, and heal stays off (§6). A rename or hardlink import is therefore safe (analysis §11, an inference from the code).

**Import-path guard.** Any path under an NZBFast download root is importable only through its Download, and only once the rule holds. IMP-009's watch and rescan sources **must not** include NZBFast roots, and a manual import that points into one is refused while any NZBFast queue row owns that folder. The importer ignores NZBFast's sidecars: `.nzbfast.journal`, `.nzbfast.manifest`, `*.nzbfast-partial`, `.nzbfast-trash`, `.nzbfast-replaced-*`, `.nzbfast-holds.*`, `.nzbfast-repair-slab.*` (IMP-008 defaults).

### 5.2 Observation and phase mapping

New client-neutral `StateDetail` values (§13) are shown in `code`.

| NZBFast row | Observation | Download phase effect |
|---|---|---|
| queue, `Queued` | Queued | clocks frozen (single download lane) |
| queue, paused or suspended | Paused | clocks frozen |
| queue, `held_for` / label `DUPLICATE` | Paused / `DuplicateHeld{of}` | §3.3 |
| queue, `deferred` / `defer_reason` | Queued / `Deferred` | clocks frozen; `no_progress` watchdog applies |
| queue, `Downloading` | Downloading (`mb`, `mbleft`, `job_bps` on the live row only) | clocks run |
| queue, `activity ∈ {server_refused, server_capacity, server_unreachable}`, or offline | Warning / `ServerOutage` | client `degraded`, Δ = 0 (DLD-053) |
| queue, quota spent, or `min_free` hold | Paused (client) | clocks frozen |
| queue, `health.completable = no` or bucket red | + `Health{bucket, completable}` | `unavailable` policy condition (§5.6) |
| queue, `Verifying`/`Repairing`/`Extracting`/`Moving` | Checking / `PostProcessing` | not complete |
| history, `Moving` | Checking / `PostProcessing` | not complete |
| history, `Completed`, rule holds | Completed, `OutputPath` = mapped `storage` | → `extracting` only if non-media archives remain (DLD-068; NZBFast leaves an archive packed beyond nesting depth 5) → `importing` |
| history, `Completed`, `password_required` | Completed / `Locked` | **new edge** `downloading → import_blocked(extract_password_required)` (§5.3) |
| history, `Completed`, `unpack_blocked_by` set | Completed / `UnpackBlocked` | `downloading → extracting` (xtractr tries the named sidecar archive); if xtractr cannot open it → `import_blocked(extract_unsupported)` |
| history, `Failed`, `auto_retry_at` set | Queued / `RetryPending{at, why}` | stays `downloading`, clocks frozen until `auto_retry_at + 10 min` grace; after that the row is treated as final |
| history, `Failed`, final | Failed + `FailReason` | §5.4 |
| missing from ≥ 3 complete snapshots over ≥ 3 min | — | `abandoned(vanished)` (DLD-039) |
| history delete acknowledged | — | `retention = removed` |

### 5.3 Locked and blocked completions

_2026-12-29._ D39 replaces the locked-download hold with failure, blocklist and search for another release. The running adapter still holds locked completions.

- **Password lock** (Q9). The default is `import_blocked(extract_password_required)` with a "supply password" action. That action calls `PasswordSetter` (NZBFast `set_password`), which unlocks in the background and re-runs finalize. The Download goes back to `downloading` (**new edge** `import_blocked → downloading`) and waits for the completion rule again. `fail_after_seconds` from the reason policy (DLD-084–088) turns an unanswered lock into `fail + blocklist + search`. **Adult defaults to immediate fail + blocklist + search**: adult posts are the most often passworded, and a manual password is rarely worth waiting for (§8).
- **Unpack blocked.** The xtractr pass (DLD-068/072) gets one attempt at the residual archive, using the job's password if known. If it cannot open it, the result is `import_blocked(extract_unsupported)`.
- **Only archives found.** A job that completes with only archive files in it, for example beyond nesting depth 5, goes through `extracting` in the same way.

### 5.4 Failure classification, retry and blocklist

The adapter classifies terminal failures with the first matching row below. `fail_message` is display-only. `fail_kind` is derived upstream from English message prefixes, and anything unrecognised becomes `local` (`nzbfast-core/src/failkind.rs:426-444`). Unrecognised combinations therefore map to `ClientOther` and increment an unknown-token counter; they never become a release fault.

| # | Condition (history `Failed`, unless noted) | `FailReason` | Retry | Blocklist | Search | Phase |
|---|---|---|---|---|---|---|
| 1 | `auto_retry_at != null` | — (`RetryPending`) | NZBFast's own, once | no | no | stays `downloading` |
| 2 | `password_required` (on `Failed` or `Completed`) | `Encrypted` | after `set_password` | per Q9 (adult: yes) | per Q9 | `import_blocked` or `failed` |
| 3 | `disk_full` or `fail_action = space` | `DiskFull` | `Retrier`, once space is back (health signal) | no | no | `import_blocked(disk_full)` |
| 4 | `fail_hint = servers` (no usable servers) | `ClientConfig` | `Retrier` after the health issue clears | no | no | `import_blocked(client_config)` |
| 5 | `fail_hint = corrupt` (the server's copies are damaged) | `ClientTransient` | `Retrier` once (another provider may serve good copies) | on the second failure | on the second failure | `downloading`, then `failed` |
| 6 | `fail_hint ∈ {nopar2, shortpost}` | `UsenetRepairFailed` / `UsenetPostGone` | — | **yes** | yes | `failed` |
| 7 | `fail_hint = retention` | `UsenetPostGone` | — | **yes** (for this client) | yes | `failed`; EVL-056 should have rejected it |
| 8 | `fail_kind = gone` | `UsenetPostGone` | — | **yes** | yes | `failed`; report `X-DNZB-Failure` if captured |
| 9 | `fail_kind = preflight` | `UsenetMissingArticles` | — | **yes** | yes | `failed` |
| 10 | `fail_kind = unrepairable` | `UsenetRepairFailed` | — (NZBFast already retried once) | **yes** | yes | `failed` |
| 11 | `fail_kind = missing` | `UsenetMissingArticles` | — (NZBFast already retried once) | **yes** | yes | `failed`; report `X-DNZB-Failure` |
| 12 | `fail_kind = transport` | `ClientTransient` | `Retrier` with backoff (5, 15, 60 min), at most 3 attempts | no | after the cap | `downloading`, then `failed` without blocklist |
| 13 | `fail_kind = local`, any other case (for example "interrupted by a restart") | `ClientOther` | `Retrier` once (journal resume) | no | after the retry fails | `downloading`, then `failed` without blocklist, plus a health warning |
| 14 | an unknown `fail_kind` token | `Other` | as row 13 | no | as row 13 | as row 13, plus the unknown-token metric |

Notes:
- NZBFast's auto-retry (Q8) covers `missing`, `unrepairable` and `transport` once, after `auto_retry_mins` (default 20; transport min(20 min, 120 s)). It re-queues under the same `nzo_id` and resumes from the article journal. Row 1 keeps bonnyread from blocklisting or re-searching while that is pending. This fixes the *arr race in which both the *arr and NZBFast download again.
- A `Retrier` call is `mode=retry` under the same `nzo_id`. bonnyread's retry counter lives on the Download (`client_retries`), and the recurrence guard (§3.9.3 of downloads.md) still applies to searches.
- The release-fault rows are what DLD-055 means by "a client `FailReason` fails and blocklists". Rows 3–5 and 12–14 are client-side faults and **must not** blocklist.
- On a final failure the client payload is removed with `history delete del_files=1`, unless a retry is pending. NZBFast has already renamed unverified files to `*.nzbfast-partial`.

### 5.5 Removal and housekeeping

- **After import** (DLD-104, IMP-044): `history&name=delete&value=<nzo_id>&del_files=1`, after the import journal commits. It requires `delete_to_trash=false`, or the data lands in the OS trash on macOS and Windows. `retention = removed` is set only once the delete is acknowledged.
- **Superseded or policy-failed while queued:** `queue&name=delete&value=<id>&del_files=1`. The undo token in the reply is ignored.
- **Orphan housekeeping** (DLD-106): queue rows carry no output path, and in-progress files sit at their final location. A directory under an NZBFast root is therefore claimed, and never treated as an orphan, when:
  - it contains `.nzbfast.journal`, or
  - its name equals (or is `<name>.N` of) any NZBFast queue row name from the `ListScope=All` listing, or
  - it is an NZBFast sidecar (`.nzbfast-*`).
  U7 (an output path on queue rows) would replace this heuristic.

### 5.6 Usenet download policies

- `no_progress` now applies to Usenet, measured on the live row's bytes and `job_bps`. The seeded default is 2 h with at least 50 MB, then `fail(search, no blocklist)` (OPN-012). Queued rows have frozen clocks, because only one job downloads at a time.
- A new condition, `unavailable`, for clients with `AvailabilityProbe`: `health.completable = no`, or the health bucket has been red for N s on a row that has not started. The seeded default is 0 s, then `fail(blocklist, search, remove_data)`. NZBFast's prober sits out while any download is active (`nzbfast-tasks/src/tasks/health.rs:28-37`), so many queued rows stay unprobed. The condition is opportunistic.
- `post_health_fail` stays off, so the decision to fail is bonnyread's typed decision rather than an opaque NZBFast failure.
- `slow_eta` is meaningful only for the live row. NZBFast reports `timeleft` only for that row, so bonnyread computes queue ETAs from cumulative `mbleft` and the current speed.
- `stop` has no NZBFast equivalent. Policies that would stop an item pause it instead (DLD-056/057).

---

## 6. Managed settings

NZBFast's behaviour-changing settings are **global**, not per job (U6), and several are on by default, run for *arr-origin jobs too, and would rename, delete, hold, move or hunt bonnyread's files. `settings.json` edits made in the NZBFast UI override its CLI flags, so drift after a user edit is expected.

**Modes** (Q3): `verify` is the default for a user-run instance, and `enforce` for an instance bonnyread manages.
- **verify:** read `get_config` on connect and on every health tick. Report differences as typed health issues. Offer one-click "apply recommended settings", which writes each value with `mode=config`, then re-reads.
- **enforce:** write any difference automatically on every tick, and log each write.
- In both modes, **safety drift blocks new submissions** to that client. The client is `unavailable(misconfigured)`, and acquisition falls back to another client or holds (EVL-096). Hygiene drift only warns.

| Setting | Required value | Why | Class |
|---|---|---|---|
| `auto_rename` | `false` | Default **on**. Moves film folders to `Title (Year) [tags]`, renames TV files, names obfuscated audio and video, runs `identify_video` (`nzbfast-daemon/src/naming.rs:634-720`) | safety |
| `rename_junk` | `false` | Default **on**. Deletes nfo/sfv/md5/txt/samples for jobs it classifies as Movie or Tv, and books and music can be misclassified as Movie | safety |
| `rename_media_only` | `false` | Keeps only media files | safety |
| `rename_from_nzb`, and every `cat_meta.<bonnyread cat>.nzb_name` | `false` / unset | Renames the folder and the biggest file | safety |
| `smart_folders` | no rule matching bonnyread's categories or jobs | Rules override `cat=` and add `tv_sort` filing | safety |
| `move_completed`, `move_completed_cats` (bonnyread categories) | empty | The mover runs after park, so `Completed` would stop being a one-step signal and `storage` would change | safety |
| `write_through`, `write_through_cats` | `false` / empty | Downloads straight into a move destination | safety |
| `early_file_publish` | `false` | Publishes files before the job completes | safety |
| `library_cats` | none of bonnyread's categories | Library mode writes `.strm` stubs instead of downloading | safety |
| `pre_queue_script` | empty | It can rename, recategorise or reject a job | safety |
| `dupe_scope` | `exact` | With the UUID name, only the same-post arm can hold a job | safety |
| `history_keep_count`, `history_keep_secs` | `0` (or larger than the import-blocked horizon) | Pruned rows would make tracked downloads vanish | safety |
| `delete_to_trash` | `false` | Otherwise `del_files` sends data to the OS trash, and removal frees no space | hygiene |
| `identity_lookup` | `false` | Default **on**: sends archive CRCs and names to srrdb (and xREL/predb with the indexer). A privacy issue, especially for adult content, and bonnyread owns identification | hygiene |
| `arr_giveup_threshold`, `arr_instances` | `0` / no bonnyread entry | The breaker calls Sonarr/Radarr v3 endpoints | hygiene |
| `alt_auto_search`, `alt_auto_switch` | `false` / `false` | `alt_auto_switch` defaults **on**. Hunt is already refused for `arr:` origin, but these are pinned explicitly | hygiene |
| `failure_link` | `off` | bonnyread reports failures itself (§3) | hygiene |
| `refeed_nzb` | `false` | Spawns child jobs from NZBs inside a post | hygiene |
| `heal_auto` | `false` | Would touch folders bonnyread is importing | hygiene |
| `skip_samples` | `false` | Never skip data on name heuristics (short adult scenes, music "sample" tracks) | hygiene |
| `post_health_fail` | `false` | bonnyread's `unavailable` policy decides | hygiene |
| `queue_finished_action` | `none` | `sleep`/`shutdown` could take the host down mid-import | hygiene |
| `watchlist`, `feeds`, `list_sources`, `indexers` | empty (warn if not) | A second grab engine spending indexer quota outside bonnyread's budgets; `watchlist.upgraded` deletes superseded copies | hygiene |
| `out_umask` | per deployment, for example `002` | The systemd unit sets `UMask=0077`, and bonnyread must be able to read, rename and delete the output | hygiene (health check probes it, §9.5) |
| `update_checks` | the user's choice | bonnyread's own version check reports NZBFast updates | — |

**Left at default and verified, not forced:** `dupe_action=pause` (§3.3), `auto_retry_mins > 0` (Q8), `par_cleanup=true`, `write_manifest=true`, `nested_max_depth ≥ 5`, `password_prompt`, `postproc_jobs`, `min_free`, `script_confined=true`.

**Written by bonnyread as its own objects:** `categories` plus `cat_meta` for the `bonnyread-*` categories (§3.1), and bonnyread's entry in `notify_targets` (§4.2).

Global settings affect the user's other NZBFast downloads too. The UI says so before "apply recommended" or before enabling `enforce`. U6 (per-job overrides, or a single `managed=1` flag) would remove this coupling.

---

## 7. Feature ownership

Legend: **B** = bonnyread owns it; **N** = NZBFast owns it; **Off** = disabled and verified (§6); **X** = exploited as an input.

| NZBFast feature | Verdict | Detail |
|---|---|---|
| Transfer: NNTP, pipelining, server tiers, SIMD yEnc, live PAR2 verify | **N** | The reason to use NZBFast. bonnyread sets nothing here. |
| In-stream extraction and the disk unpack ladder, nesting ≤ 5, password lookup (`passwords.txt`, remembered winners) | **N** | xtractr handles only residual archives (§5.3). |
| Settle-time deobfuscation (PAR2 FileDesc, SFV/MD5, yEnc names) | **N** | Always on, and harmless. |
| Repair ladder, recovery-volume fetch, repair deferral | **N** | |
| Auto-retry (one, journal resume) | **N** (Q8) | bonnyread models `RetryPending` and adds its own `Retrier` calls for client-side faults. |
| Duplicate detection | **B**, neutralised | UUID name, `exact` scope, `held[]` handling (§3.3). |
| Renaming, junk sweep, Smart Folders, `rename_from_nzb`, identity lookup | **Off** (safety) | bonnyread names and files everything (import design). |
| Mover, write-through, early publish | **Off** | |
| Post-processing and pre-queue scripts | **Off** | `script=None`; bonnyread's processing hold replaces them. |
| Built-in indexer, Newznab façade, Spotnet, predb | **Off** by default; optional **X** | If the user enables header indexing, it can be added as an ordinary `newznab` indexer preset (ACQ-017/020), using the NZB key and not the full key. It serves tv and movie search only; its `/getnzb` NZBs are synthesised from headers and carry no X-DNZB headers. |
| External pull search, `addnzblnk` | **Off** | Keep NZBFast's `indexers` empty. |
| Watchlist, Plex list sources, RSS rules | **Off** | A second grab engine. |
| Hunt, spares, alternate switch | **Off** | Inert for `arr:` origin anyway. The idea is reused: before a redownload, bonnyread compares message-id sets so it does not re-grab a re-index of the same dead post (EVL-058, `nzb_post_hash`). |
| FailureLink report and regrab | **Off**; **B** reports | §3 step 1. |
| Give-up breaker | **Off**; **B** | DLD-093's recurrence guard. |
| `nzb_preview` | **X**, opt-in (Q7) | At submit only, top candidate, bounded, advisory. Never an evaluation input (EVL-002). |
| Post-health prober on queue rows | **N** annotates; **B** decides | `unavailable` condition (§5.6). |
| `preflight_verdict` (10% STAT sample before start) | **N**, optional | A cheap early `preflight` failure on metered block accounts; maps to row 9 of §5.4. |
| Media facts (`media`, `media.mismatch`) | **X**, advisory (Q12) | Shown in the queue UI as an early "name says 2160p, stream is 1080p" warning. bonnyread's own probe (IMP-028) is the authority, and the facts never drive decisions in P1. |
| `.nzbfast.manifest` (whole-file MD5s) | ignored in P1; later **X** | Could verify cross-filesystem copies (IMP-053) without re-hashing. |
| Heal and library repair | **Off** | Out of scope. |
| Retention insurance (pre-banking paused grabs) | later **X** | Could turn delay-policy waits into near-instant imports (`priority=-2` plus `insurance_cap_gb`). It changes the DLD-013 ordering, so it needs its own spec item. Not P1. |
| Streaming, `/m3u`, preview remux, library `.strm` | **N**, unused | `/stream` byte-serving is unauthenticated (§9.4). |
| Poster wall, notifications to Kodi, Plex, Discord and others | **N**, unused | bonnyread has its own notifications. The user may keep NZBFast's. |
| Scheduler, quotas, speed limits | **N** | bonnyread observes their effects (paused, quota) and freezes clocks. |
| Prometheus `/metrics` | **N** | Not scraped by bonnyread. The user can scrape it directly. |

---

## 8. Media-type specifics

All media types share the completion rule, the UUID name and the managed settings. The differences:

| Kind | Hazard with NZBFast | Handling |
|---|---|---|
| **Music** | The smart dupe key `artist album/year` ignores category and format, so an MP3→FLAC upgrade would be held. | UUID plus `exact` scope (§3.3). |
| | An album name without a format token, or the documented miss `Adele-30-2021-C4`, can classify as Movie and then get `rename_junk`/`auto_rename` passes. | These settings are safety-class and off (§6). |
| | Multi-disc trees: kept since the relpath-preserve change of 2026-08-29 (`nzbkit-base/src/disk/relpath.rs`). | Minimum version ≥ 1.7.1 (§11). The importer groups a flattened `01.flac`/`01 (2).flac` by disc tags. |
| | With `auto_rename` off, NZBFast never names or adds an extension to an obfuscated extensionless file. | The importer content-sniffs extensionless files (FLAC, ID3/MP3, MP4/M4B, Ogg, EPUB, PDF, MKV/MP4). |
| | CUE plus single-image FLAC. | Import concern: split at import, or reject at decision time from bonnyread's own parse of the NZB subjects (not `get_files`, which cannot see a job before it exists). |
| | A missing cover, cue or log that no PAR2 set covers may fail a whole album (NZBFast's census forgives only `JUNK_EXTS`; inferred, untested). | On `fail_kind=missing` for music, compare the cached NZB with what landed before blocklisting. Upstream ask (§14). |
| **Books** | The ebook and audiobook of one book share a smart dupe key. | UUID. Separate `bonnyread-ebook` and `bonnyread-audiobook` categories. |
| | An obfuscated, extensionless EPUB/CBZ could be unzipped into its parts (content guard only for stubbed archives; inferred, needs a repro). | The importer detects an EPUB-shaped tree (`mimetype` + `META-INF/container.xml`) and fails it as `extract_corrupt`. Upstream ask (§14). |
| | Audiobook part order. | Order by tag track or disc number, then natural filename order, and warn when names are still hashes. |
| | Nested zip-in-rar packs, headerless `.001` m4b splits (disk ladder, about 2× space). | `nested_max_depth ≥ 5`. The "only archives found" rule (§5.3). bonnyread's own free-space check (NZBFast reserves no space per job). |
| **Comics** | New capability (Kapowarr has no Usenet). | `bonnyread-comics`. `.cbz`/`.cbr`/`.cb7` are never unpacked when named (`nzbkit-base/src/zip.rs:78-81`, `names.rs:106`), and DLD-066 treats them as media, not archives. |
| **Adult** | The most obfuscated and most often passworded posts. | Default: a password lock fails, blocklists and searches again (Q9). |
| | Privacy. | `identity_lookup=false` is required. Optionally run NZBFast with `NZBFAST_NO_ENRICH=1`, and never enable the indexer or wall. |
| | Short scenes and sample rules. | `skip_samples=false` and `rename_junk=false`. bonnyread's sample rule uses the per-scene runtime. |
| | Identification. | External codes (for example `MIKR-058`) come from the grab record first, then the file name, then the folder. Fuzzy matches need confirmation (Eros behaviour). |
| | Priority. | Low (§3.2), never ahead of primary media. |

---

## 9. Deployment and HA

### 9.1 Outside bonnyread's HA

NZBFast is one stateful daemon per data directory, guarded by `.spool/serve.lock`. That lock is **silently skipped** on filesystems that cannot lock (`nzbfast/src/serve/startup.rs:407-470`). NZBFast has no clustering or replication. So:
- Each `kind=nzbfast` client row is one NZBFast process and a **single point of failure** for the Usenet it serves. bonnyread's HA guarantees only that polling, submission and webhook ingest survive the loss of a *bonnyread* node.
- While NZBFast is down: grabs hold as `Pending(ClientUnavailable)` (EVL-096), clocks freeze (client `degraded`), a health issue is raised, and nothing vanishes (no complete snapshot).
- No lease is needed for polling (§4.1). Webhook ingest runs on any API node and is converted into a poll hint (work-placement table in 01-architecture).

### 9.2 Topologies (Q4)

_2026-12-29._ D35 selects Kubernetes with PostgreSQL for P1. D39 adds chart-managed, preconfigured NZBFast alongside the external option. The chart must reconcile the default UIDs 65534 and 65532 on shared paths. This is built ([#390](https://github.com/gpdl49/bonnyread/pull/390)): bundled NZBFast runs as 65532, like Bonnyread.

| Topology (DEP-001) | NZBFast placement |
|---|---|
| A: desktop, single user | Installed and run by the user (macOS app or LaunchAgent; Windows per-user `nzbtray`; Linux systemd). **NZBFast has no Windows service mode**, so it runs only while that user is logged in, while bonnyread's core runs as an OS service. This mismatch is documented. bonnyread supervising NZBFast as a child of its own service is a later option (Q4). |
| B: containers | An `nzbfast/nzbfast` container beside bonnyread on a private network. `/config` on a local volume. The download volume mounted at the **same path** in both containers. |
| C: Kubernetes HA | A single-replica StatefulSet (`strategy: Recreate`), with an RWO block PVC for `/config` (not NFS: the lock and fsync matter) and the shared RWX media/download volume at the identical `mountPath` on every bonnyread pod. An optional Helm values block (`nzbfast.enabled`, default off) is the only managed mode proposed for P1. |

### 9.3 Multiple instances (Q5)

_2026-12-29._ D36 keeps one NZBFast instance in P1 and adds multiple instances with instance-failure behaviour in P2.

Several `kind=nzbfast` rows are allowed. Client selection (DLD-023: tags, priority, round-robin) chooses between them, and `client_ref` is scoped to the client row, so per-install `nzo_id` counters cannot collide. One instance is the documented norm. Two rows must never point at the same NZBFast instance: the health check compares `runtime`/config fingerprints and refuses a duplicate.

### 9.4 Network binding

NZBFast listens on `0.0.0.0:6789` by default, speaks plain HTTP unless TLS is configured (restart-bound), and serves `/stream` bytes **without authentication**. The deployment guide therefore requires one of:
- bind to `127.0.0.1` (topology A) or a private container network (B/C), with no published port;
- or native TLS, or a TLS proxy, when NZBFast is on another host.

NZBFast has no URL-base support, so it cannot sit under a sub-path.

### 9.5 Paths and permissions

- NZBFast reports `storage` verbatim and has no path translation. Identical mount paths are preferred. Otherwise a per-client remote path mapping (DLD-024) translates.
- The NZBFast download root must be on the **same filesystem as the library** for rename or hardlink imports (IMP-089/090, A5). Otherwise imports fall back to copying, visibly.
- Ownership: the container uses a PUID/PGID entrypoint. Set `PUID`/`PGID` to bonnyread's UID (65532) or a shared group, plus `out_umask=002`. The health check writes, reads, renames and deletes a probe file in each bonnyread category directory, as bonnyread's user.
- Disk: bonnyread's free-space checks stay. NZBFast reserves nothing per job, and resumed or disk-ladder jobs need about 2× space.

---

## 10. Security

### 10.1 The API key is a root credential

The full key can read deobfuscated provider passwords (`server_secret`), export a backup containing the key itself (`backup_export`), change scripts (and so run code on the NZBFast host), and shut the daemon down. bonnyread needs the full key: the add-only `nzbkey` cannot read queue or history, retry, or set passwords.
- Stored as a **write-only secret** in the database (D16, PLT-022, API-015). It is never returned by the API and never shown after entry.
- Sent only in the `X-Api-Key` header, never in the query string (Sonarr logs full URLs with the key).
- Outbound URLs are never logged with query strings.
- The adapter uses a fixed **mode allowlist** (§2.1). The root-level modes in §2.3 are unreachable from bonnyread code.
- Auth failures (403) are never retried in a loop. The bad-key ladder is per source IP, and behind a proxy every client shares one IP.
- The client's SSRF class is `admin_configured` (PLT-117/118/120), so private and loopback addresses are allowed. TLS verification is always on when https is used (IAM-004), with optional certificate pinning.

### 10.2 Other secrets

`webhook_secret` (generated, 32 random bytes, per client row) and indexer or release passwords passed at `addfile`. NZBFast stores provider passwords only obfuscated (`obf1:` XOR). That is NZBFast's own posture, and bonnyread never reads them.

### 10.3 Webhook HMAC vs IAM-003

IAM-003 allows credentials only in headers or cookies, and DLD-026's notify endpoint expects a scoped bonnyread API key. NZBFast webhooks cannot send one: they carry only `X-NzbFast-Event`, `X-NzbFast-Delivery` and an optional `X-NzbFast-Signature`. The per-target `token` field serves other notification kinds, not a bearer header (U11). Two options:
- **Poll only** (Q2, the P1 recommendation). No IAM change is needed, and the 5 s revisioned poll is cheap.
- **A signed-inbound-webhook exception** to IAM-003, for a listed endpoint only: a valid HMAC over the exact body, with that client's `webhook_secret`, authenticates a system principal that holds nothing but "trigger a poll of client {id}". There is no timestamp, so replays are possible. They are harmless (a poll) and deduplicated by delivery id. The verification primitive lives in the platform layer (12-platform §9), in case other signed inbound sources appear.

---

## 11. Versioning and compatibility

_2026-12-29._ D39 accepts the qualified range, warns and continues above it, and retains blocking for unsafe settings. Renovate version updates run qualification. The current exact-version check is still in use.

NZBFast has no API version field, no OpenAPI and no stability statement for native modes. The only frozen contract is `playback` "contract v1". Settings names are called stable. It has published 32 release tags in two months (v1.0.10 → v1.7.1). Security fixes go to the latest release only. Development happens in a private tree, and the public repo receives snapshots.

1. **Minimum version (hard floor).** `1.7.1`, the analysed version. It includes relpath-preserve (§8), the `held` add reply, `dashboard` events and `nzb_preview`. Below the floor the client is `unavailable(version)`.
2. **Tested range (soft ceiling).** bonnyread declares the highest NZBFast version its fixtures cover. Above that the client works, with a health warning.
3. **Contract fixtures.** For each supported NZBFast release, recorded responses for `version`, `get_config`, `addfile` (normal, held, error), `queue`, `history` (completed, locked, blocked, each failure kind, retry pending), `dashboard` (changed, unchanged, reset), `retry`, `set_password`, deletes and 403. The adapter's parser tests run against all of them in CI. Parsing is lenient: unknown keys are ignored, and optional keys may be missing. A **required-key list**, the fields the completion rule and the failure table need, fails the test loudly.
4. **Nightly drift job.** Runs the contract suite against the latest `nzbfast/nzbfast` image, in a scratch container with a local NNTP fixture (`postfast` can generate layouts), and opens an issue on drift.
5. **Runtime guards.** Unknown `fail_kind`, `fail_hint`, `fail_action` or `activity` tokens increment a metric and raise a health warning, and the row falls back to the safe mapping (§5.4 row 14). A missing required key makes the snapshot incomplete, so nothing vanishes.

### 11.4 Health check (DLD-025 for NZBFast)

The check covers, in order:
- reachability, and `mode=version` within the floor and ceiling;
- that the full key works (`get_config` succeeds);
- managed-settings drift (§6);
- `servers` configured and enabled;
- the path probe (§9.5);
- the instance fingerprint (§4.4);
- `warnings[]` relayed (password prompts, disk, quota);
- webhook target health, if enabled.

---

## 12. Licensing

- NZBFast is **GPL-3.0-or-later** (`LICENSE`, `COPYRIGHT.md`). bonnyread is AGPL-3.0 (D5).
- **Over HTTP they are separate programs** communicating at arm's length, so neither licence reaches the other.
- **No linking.** bonnyread never links NZBFast's crates or the `nzbfast-ffi` C-ABI staticlib. That would be licence-compatible (GPLv3/AGPLv3 §13), but it would embed a whole Rust daemon and toolchain in a Go binary and couple bonnyread to an unstable internal API.
- **Distribution.** bonnyread does not ship NZBFast binaries in P1. A Helm values block that references the upstream image is not distribution. If a future managed mode (Q4) bundles or co-installs the NZBFast binary, bonnyread takes on GPL-3.0 duties for that binary: licence text, and source offer or a source link for the exact version. The same applies to the non-free `unrar` fallback in NZBFast's image.
- D5 gains a note to this effect (see D21).

---

## 13. Internal client interface

The `Client` interface from downloads.md §3.3 stays. It has five torrent implementations plus the torrent blackhole and DDL, and the policy evaluator, snapshot guard, vanished logic, submit and reconcile flow and HA placement are all written against it. NZBFast becomes one implementation. Its richer data enters through **client-neutral** fields and **optional capability interfaces**, so the pure policy function and the phase machine never learn NZBFast's vocabulary.

**Rule:** nothing outside `internal/download/clients/nzbfast` may reference an NZBFast mode name, setting name or token.

```go
// Caps changes (downloads.md §3.3)
ClientMarker MarkerKind // InfoHash | NzbName | FileName | JobID   (PPParam removed)
Unpacks      bool       // true for NZBFast
Push         PushKind   // None | CompletionHook | SignedWebhook
RetryPending     bool   // client may auto-retry under the same ref
LockedCompletion bool   // client can finish "completed but locked/blocked"
ContentFacts     bool   // rows carry probed media facts
AvailabilityProbe bool  // pre-submit probe available

// Observation additions (client-neutral)
StateDetail ∈ {…, PostProcessing, RetryPending, DuplicateHeld, Deferred,
               ServerOutage, Locked, UnpackBlocked}
RetryAt      *time.Time
HeldFor      *ClientRef
Health       *struct{ Bucket string; Completable Tri }
ContentFacts *struct{ Resolution, VCodec, HDR string; Mismatch bool } // advisory
FailReason ∈ {None, UsenetMissingArticles, UsenetRepairFailed, UsenetUnpackFailed,
              UsenetPostGone, Encrypted, DuplicateRejected, DiskFull,
              ClientTransient, ClientConfig, ClientOther, Other}

// Optional capability interfaces, discovered by type assertion and gated by Caps
type PasswordSetter     interface { SetPassword(ctx, ref ClientRef, pw string) error }
type Retrier            interface { Retry(ctx, ref ClientRef) error }            // same ref
type AvailabilityProber interface { Probe(ctx, p Payload) (Availability, error) } // advisory
type ManagedConfig      interface { Check(ctx) ([]ConfigDrift, error); Apply(ctx, keys []string) error }
type ChangeFeed         interface { Changes(ctx, cursor Cursor) (Changes, Cursor, error) }
type EventVerifier      interface { Verify(hdr http.Header, body []byte) (ClientRef, bool) }
type Prioritizer        interface { SetPriority(ctx, ref ClientRef, p Priority) error }
```

- NZBFast does **not** implement `Labeler`, `Stopper`, `FileSelector`, `Reannouncer`, `GlobPusher` or `SeedLimitSetter`.
- `Remove(ref, deleteData)` means queue delete or history delete with `del_files`, and "not found" counts as success.
- The generality that is now dead goes: marker kind `pp_param`, the Usenet blackhole kind, `blackhole_usenet` in `DownloadClient.kind`, and the Usenet text classifier (DLD-005).
- `DownloadClient.kind` becomes `qbittorrent | transmission | deluge | rtorrent | nzbfast | blackhole_torrent | aria2 | flood | ddl`.
- NZBFast client settings: `url`, `api_key` (secret), `webhook_secret` (secret, generated), `webhooks_enabled`, `managed_config ∈ {verify, enforce}`, `category_base`, `remove_completed`, `remove_failed`, `min_version` (read-only, from bonnyread's build).
- `Download` gains `client_epoch`, `client_retries`, `nzb_sha256` and `nzb_post_hash`, plus `dnzb_headers` (JSON).

---

## 14. Upstream feature requests

Each has a workaround in this design. Filing them is Q13.

| # | Request | Why | Workaround until then |
|---|---|---|---|
| U1 | A versioned native API contract (`/api/v2`, or `contract=N`) in the manner of `playback` contract v1, ideally with a JSON Schema or OpenAPI document | Weekly releases, and no promise on native keys | Floor, ceiling, fixtures and a nightly drift job (§11) |
| U2 | A client-supplied id or idempotency key on `addfile` (`client_id=<uuid>` returns the existing `nzo_id` on a repeat) | Crash-safe submit without check-then-add | Marker search before the add (§3 step 4) |
| U3 | Opaque client metadata on adds, echoed on rows and events | Correlation without overloading the name | UUID as the name |
| U4 | A stable install UUID in `mode=version` and on events | Reinstall detection, multi-instance keys | Fingerprint heuristic (§4.4) |
| U5 | A persistent or epoch-stamped event cursor, and a long-poll `events` wait | Events missed across a restart | Full resync on reset (§4.3) |
| U6 | Per-job overrides on add (`rename=off`, `dupe=off`, `cleanup=off`, `identity_lookup=off`), or one `managed=1` flag | Avoid changing global settings on a shared instance | Managed global settings (§6) |
| U7 | The output directory on queue rows and on `job.added`/`job.completed` | Orphan housekeeping; path known before completion | Journal and name heuristic (§5.5) |
| U8 | An explicit `origin`/`client` parameter with documented "manager-owned" semantics (no hunt, no storage-deleted flip) | bonnyread relies on undocumented UA inference | Stable UA plus contract tests (§4.5) |
| U9 | A final-output manifest API (`get_outputs&value=<id>`: relative path, size, MD5) | Import without walking; verification | Walk `storage`; `.nzbfast.manifest` later |
| U10 | A typed terminal-state vocabulary (`CompletedLocked`/`Blocked`, `FailedRetryPending`), and typed failure codes for all classes rather than message prefixes | Removes the multi-field completion rule and the `local` catch-all | §5.1 rule and the §5.4 table |
| U11 | An auth-header option for webhook targets (`Authorization: Bearer <token>`) | Push with a normal scoped bonnyread key, with no IAM exception | Poll only, or the HMAC exception (§10.3) |
| U12 | `dupe_ok=1` honoured on `addfile` for full-key callers | Explicit bypass for manager-chosen upgrades | UUID plus `exact` scope |

From the media review (lower priority): a separate "repair obfuscated names only" switch, decoupled from `auto_rename`; an EPUB/ODF/OOXML content guard for offset-0 zips; census tolerance for uncovered music and book furniture (`jpg`, `cue`, `log`, `m3u`).

---

## 15. Risks

| Risk | Likelihood / impact | Mitigation |
|---|---|---|
| API drift: native keys change or vanish in a weekly release | High / high | §11 floor, ceiling, fixtures, nightly drift job, lenient parsing, required-key list, unknown-token metrics; U1 |
| Bus factor about 1: pseudonymous maintainer, private upstream tree, AI-assisted development, fixes for the latest release only | Medium / high (no Usenet if the project stalls) | HTTP-only coupling; the adapter is one package behind `Client`. The accepted cost of D21: no second Usenet adapter to fall back to, so a new adapter would be new work. Documented in D21. |
| `dashboard` mode is documented as dashboard-only | Medium / low | Fall back to `queue` plus `history&nzo_ids=` polling (always correct, just heavier) |
| `fail_kind` is derived from English prefixes, so a reworded message changes the class | Medium / medium | The `local` catch-all maps to non-blocklisting `ClientOther`; fixtures per release; U10 |
| Global settings changed in NZBFast's UI | High / high (renames, moves, holds) | §6: verify every tick, and safety drift blocks submissions |
| The user's other NZBFast downloads are affected by forced settings | Medium / low | Explicit consent in the UI; U6 |
| Undocumented `arr:` origin behaviour changes | Low / high (storage-deleted flip after import, self-hunt) | Contract tests; U8 |
| Single download lane: large jobs block small ones | High / medium | Priority mapping (§3.2) |
| No incomplete folder: a scan imports partial files | Medium / high | Import-path guard, no watch or rescan on NZBFast roots (§5.1) |
| SPOF, and `serve.lock` skipped on NFS | Medium / medium | Topology C on an RWO block PVC; single replica; documented (§9) |
| No Windows service mode in topology A | High on Windows / medium | Documented; Q4 later option |
| Unauthenticated `/stream` exposed on `0.0.0.0` | Medium / medium | Binding requirement and a warning in the health check if NZBFast answers on a non-private address (§9.4) |
| Webhook replay or spoofing | Low / low | HMAC, delivery dedupe, poll-only effect (§10.3) |
| `nzb_preview` spends indexer grabs and rarely runs on busy installs | Medium / low | Opt-in, at submit only, reuses the fetched bytes (Q7) |

---

## 16. Open questions

_2026-12-29._ D39 resolves this table. Q4, Q6 and Q9 change to chart deployment, a qualified range and failure with blocklist/redownload, respectively. Q4 and Q6 are built (#390, #389); Q9 is not (delivery-plan task P7). Q5 is one instance for P1 and moves multi-instance support to P2 (D36). D39 confirms the other P1 outcomes in the “Implemented (2026-12-27)” column.

Each is **Proposed — awaiting user decision**: no decision record confirms any of them. The last column says what the code does as of 2026-12-27; it is not a decision. OPN-139 onward now track unrelated items, so a question that stays open needs a new, unused OPN number.

| # | Question | Options | Recommendation | Implemented (2026-12-27) |
|---|---|---|---|---|
| Q1 | Submission by upload or URL | (a) `addfile` with bytes fetched by bonnyread; (b) `addurl`; (c) NZBGet `append` | **(a).** ACQ-129 already requires it. It keeps indexer keys and backoff in bonnyread, and lets bonnyread hash, cache and probe the same bytes. *Proposed — awaiting user decision.* | As (a): multipart `addfile` with the bytes bonnyread fetched, named by the Download UUID. |
| Q2 | Webhooks or polling | (a) poll the revisioned dashboard only; (b) poll plus signed webhooks as hints, which needs the IAM-003 exception | **(a) for P1**, with (b) specified but off (`webhooks_enabled=false`) until the IAM exception is accepted or U11 lands. The latency gain over a 5 s cheap poll is small. *Proposed — awaiting user decision.* | Polling only, no webhooks. Each active Download reads the queue and history every 2 s instead of the revisioned dashboard; a schedule row also checks the version. |
| Q3 | Should bonnyread change NZBFast settings? | `enforce`, `verify`, off | **`verify` by default, with one-click apply; `enforce` for managed instances.** Safety drift blocks submission in both modes. No "off". *Proposed — awaiting user decision.* | Verify only. Settings drift blocks submission and raises a health issue. No one-click apply and no `enforce`. |
| Q4 | Who runs NZBFast? | (a) always user-installed; (b) optional managed mode (desktop supervision, Helm); (c) mandatory managed mode | **(a) for P1, plus an optional Helm values block (C).** Desktop supervision waits on the Windows service gap, GPL distribution duties and release cadence. *Proposed — awaiting user decision.* | User-installed only. The Helm chart requires an external `nzbfast.url`; it has no block that deploys NZBFast. |
| Q5 | Multiple NZBFast instances | N rows, or exactly one | **Allow N** (refs are scoped per row); document one as the norm. *Proposed — awaiting user decision.* | Exactly one instance, from environment variables. |
| Q6 | Version pinning | hard floor, tested range, none | **Hard floor (1.7.1) plus a tested ceiling that warns**, with fixtures per release and a nightly job against latest. *Proposed — awaiting user decision.* | Qualified releases 1.7.1 to 1.11.0 are accepted, a newer stable release warns, and an older or unreadable version blocks (#389). |
| Q7 | Pre-grab availability check (`nzb_preview`) | none; at submit; in interactive search | **At submit, opt-in, top candidate only, bounded; unknown means proceed.** Never in evaluation. An interactive-search "check availability" button can come later. *Proposed — awaiting user decision.* | Not implemented. |
| Q8 | Who owns the automatic retry? | NZBFast (`auto_retry_mins > 0`, bonnyread models `RetryPending`); bonnyread (`auto_retry_mins=0` plus `Retrier`) | **NZBFast owns its single transient retry** (keeps the default, journal resume, covers propagation delay); **bonnyread owns every further retry** through `Retrier` (§5.4). Note: the *arr and ecosystem reviews recommended `0`; this design prefers fewer forced settings and one fewer race with removal, which `RetryPending` already handles. *Proposed — awaiting user decision.* | NZBFast's pending retry is modelled as `downloading`; `auto_retry_mins` is not checked. No `Retrier`: a final failure fails the Download, and an automatic grab may search again. |
| Q9 | Password-locked Usenet downloads | fail and blocklist (the *arr "encrypted" behaviour), or `import_blocked` with a supply-password action | **`import_blocked(extract_password_required)` plus `PasswordSetter`, with `fail_after_seconds` turning it into fail + blocklist; adult defaults to immediate fail + blocklist + search.** *Proposed — awaiting user decision.* | `import_blocked` with detail `password_required`. No `PasswordSetter`, `fail_after_seconds` or adult default. |
| Q10 | Priority mapping | constant Normal; source-based; per kind | **Per-kind baseline plus a source adjustment, clamped −1…1, never Force** (§3.2). *Proposed — awaiting user decision.* | Constant Normal (`priority=0`). |
| Q11 | Multi-title packs (EVL-092) and the same-post dupe arm | one Download with cross-Title targets; attach by release identity | **Attach on the same release identity across Titles** (extend EVL-091). It fixes NZBFast's message-id twin and qBittorrent's single-hash problem alike. *Proposed — awaiting user decision.* | Attach by release identity within one Title only. |
| Q12 | Which NZBFast extras to use | media facts, manifest verification, stream preview, retention insurance | **P1: media facts, advisory only.** Manifest verification and insurance later, as their own spec items. None may drive decisions. *Proposed — awaiting user decision.* | None of these. Only the reported free disk space is read, as a submission gate. |
| Q13 | Upstream engagement | file U1–U12 now, or wait | **File them now**, prioritising U1, U2, U4, U6, U7 and U10. The design does not depend on any of them. *Proposed — awaiting user decision.* | Not determinable from this repository. |

---

## 17. Spec follow-up (once D21 is decided)

[spec-impact.md](../analysis/nzbfast-reviews/spec-impact.md) §1 lists every affected requirement, with a verdict and an amendment sketch. In summary:
- The main rewrite is `05-downloads.md`: DLD-005, 013, 014, 017, 018, 020–022, 025–030, 034–036, 039, 042, 045, 051–059, 068, 072, 073, 094, 104, 106, 119 and 122–123, plus new requirements for managed config, `RetryPending`, duplicate hold, instance identity and origin.
- Smaller amendments to 00, 01, 03 (X-DNZB capture), 04 (EVL-056 retention, EVL-092), 06 (IMP-008/009/028/053), 10/11 (IAM-003 if Q2 = b), 12, 13 (DEP-001/030/042/070, Helm), 14 (roadmap P1 row, fixtures task) and 15 (new OPN numbers; OPN-139+ are taken).
- `design/downloads.md` §1.1 O4/O19, §3.2, §3.3, §3.5 and §4.3 are then edited for consistency. Under CONVENTIONS, D21 overrides them in the meantime.

Where this design departs from the spec-impact sketch:
- `fail_kind=local` maps to the non-blocklisting `ClientOther` (a single retry), not specifically to "interrupted".
- `finalizing` was dropped from the completion rule.
- `dupe_action` stays `pause`.
- `unpack_blocked_by` goes through `extracting` before `import_blocked`.
- Webhooks are off in P1.
