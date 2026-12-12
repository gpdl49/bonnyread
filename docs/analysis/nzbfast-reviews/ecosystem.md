# NZBFast review: ecosystem apps (Prowlarr, autobrr, Cleanuparr, Unpackerr, Kapowarr, Jackett)

> Review note (2026-09-29), one of four inputs to [design/nzbfast-integration.md](../../design/nzbfast-integration.md). The background notes it cites (`api.md`, `engine.md`, `platform.md`) were working notes; where they differ, [analysis/nzbfast.md](../nzbfast.md) is authoritative. Claims found to contradict that analysis or the NZBFast source are marked **[Corrected]** inline. Recommendations here are inputs, not decisions; the design doc records which were adopted.

Scope: Prowlarr, autobrr, Cleanuparr, Unpackerr, Kapowarr and Jackett, measured against the decision that NZBFast is the only Usenet client. The second half weighs NZBFast's overlapping features against bonnyread's responsibilities.

Sources: I read the code offline only. Ecosystem paths are relative to `submodules/<app>/`. NZBFast paths are relative to `submodules/nzbfast/crates/` at 370da77. NZBFast facts not re-cited come from `api.md` and `engine.md` in this folder. Spec ids refer to `docs/spec/*`.

## 0. Headlines

1. **Only three places in the ecosystem actually drive a Usenet client.** They are Prowlarr manual grabs, autobrr's SAB/NZBGet actions and the Sonarr-style PVR adapters.
   - Cleanuparr has no SAB/NZBGet client.
   - Unpackerr skips Usenet by default.
   - Kapowarr and Jackett have no Usenet support at all.
   - So "NZBFast-only" retires very little ecosystem behaviour. What changes is **bonnyread's own spec**: DLD-027, DLD-029, DLD-036, DLD-068 and DLD-104.
2. **The single best integration point is `nzb_preview`, but only as an advisory, opportunistic signal.**
   - It refuses to run while any download is active (`nzbfast-daemon/src/postprobe.rs:168-170` returns `"downloading"`).
   - It STATs only 8 articles (`nzbfast-core/src/health.rs:43`).
   - It runs one probe at a time with a 25 s ceiling (`nzbfast-api/src/api/queue/preview.rs:40`).
   - bonnyread must fetch the NZB first, which spends an indexer grab. It can never be a gate.
3. **The NZBFast features that duplicate bonnyread are inert for bonnyread-tagged jobs, or can be made inert.**
   - These are FailureLink regrab, alt hunt, give-up breaker, watchlist, RSS, the indexer and the poster wall.
   - The `arr:<ua>` origin already disables hunt and alternate search.
   - `nzbname=<uuid>` removes the dupe smart key and the give-up target parse.
   - FailureLink only fires on NZBFast-side URL fetches, which bonnyread never uses (ACQ-129).
   - **The renaming and junk passes are ON by default and are not origin-gated. They are the real hazard.**
4. **Gaps in bonnyread that the ecosystem review exposes:**
   - G1: no X-DNZB-* header capture or failure report in the acquisition Fetch path.
   - G2: no Usenet `no_progress` or stalled policy, although NZBFast can sit on a dead post.
   - G3: the Usenet completion rule must use NZBFast fields, not "SAB history `Completed`".
   - G4: no "pre-bank" use of NZBFast insurance for delay-policy grabs.
   - G5: failed-import strikes are covered for Usenet only indirectly.

---

## 1. Ecosystem behaviour → problem → NZBFast equivalent → recommendation

### 1.1 Prowlarr

| # | Behaviour (file:line) | Problem it solves | NZBFast equivalent | Recommendation |
|---|---|---|---|---|
| P1 | Manual-grab Usenet clients: `UsenetClientBase.Download` picks `AddFromLink` when `redirect` is set, else fetches and calls `AddFromNzbFile` (`NzbDrone.Core/Download/UsenetClientBase.cs:35-50`). Clients: Sabnzbd, Nzbget, NzbVortex, UsenetBlackhole, UsenetDownloadStation, Pneumatic (`Clients/*`). | Send a release from indexer search straight to a downloader, without a PVR. | `addfile` (multipart) / `addurl` (daemon fetches synchronously, `nzbfast-daemon/src/fetch.rs:396`). | **bonnyread owns it.** Interactive grabs go through the normal grab path (ACQ-126 Fetch → DLD-013 → `addfile`). Build one NZBFast adapter and drop the other five Usenet clients. |
| P2 | Newznab indexers are forced to `Redirect=true` (`Indexers/Definitions/Newznab/Newznab.cs:24,152`, migration 043, `Prowlarr.Api.V1/Indexers/IndexerController.cs:35`). Usenet `/{id}/download` always sends a 301 to the unprotected link (`NewznabController.cs:266-270`). Side effect: NzbVortex, UsenetBlackhole and DownloadStation throw on the link path (`NzbVortex.cs:142-144`, `UsenetBlackhole.cs:26-28`, `UsenetDownloadStation.cs:290-292`), so they cannot grab from Newznab through Prowlarr. | Avoids proxying NZB bytes; lets the client fetch the NZB itself. | `addurl` would have NZBFast fetch the URL and read X-DNZB-Failure (`fetch.rs:386-389`). | **Do not use `addurl`.** ACQ-129 already bans passing authenticated URLs to the client. The 301 leaks the indexer API key to the downloader, and Prowlarr also stores the raw URL in History (`NzbDrone.Core/History/HistoryService.cs:206`). bonnyread fetches the bytes and uploads with `addfile`. The price is that NZBFast's FailureLink never sees the header, so bonnyread must capture it (G1). |
| P3 | Proxy link `{server}/{id}/download?apikey=<Prowlarr key>&link=<AES(url)>` (`Download/DownloadMappingService.cs:28-42`, key `Security/ProtectionService.cs:25-29`). | Hides the indexer key from downstream apps. It exposes Prowlarr's own key instead. | NZBFast newznab `/getnzb` links embed the caller's key (api.md §Newznab). | **Non-goal** (ACQ non-goals: no API keys in download URLs). Nothing is needed, because the client never fetches tracker URLs. |
| P4 | Grab and query limits: `IndexerLimitService.AtDownloadLimit` counts `ReleaseGrabbed` history rows, **including unsuccessful ones** (`Indexers/IndexerLimitService.cs:29-48`). It is checked only on the Newznab `/download` endpoint (`NewznabController.cs:237`), **not on UI grabs**. Retry-After comes from the Nth row (:71-105). | Stops indexer API/grab caps being exceeded. | NZBFast's own `indexers` have `hits_per_day`/`grabs_per_day` (`nzbfast-meta/src/newznab.rs:149-171`). These apply only to its own pull search. | **bonnyread owns it** (ACQ-065 to 068: every grab takes a budget ticket, whatever its purpose). New cost to add: any `nzb_preview` pre-grab probe must take a `grab` ticket, because the NZB must be fetched. Reuse the ACQ-134 payload cache so the eventual submit doesn't fetch twice. |
| P5 | Indexer 429 → `TooManyRequestsException.RetryAfter` → `RecordFailure` (`Indexers/HttpIndexerBase.cs:227-325`, `Download/DownloadService.cs:97-106`). | Backoff. | none | bonnyread owns it (ACQ-111 `rate_limited`). |
| P6 | **No X-DNZB-\* handling, no failure reporting to indexers** (grep: none). | n/a (Prowlarr's gap). | NZBFast `failure_link=off\|report\|regrab`. It runs only for post-unavailability final failures (`nzbfast-daemon/src/daemon_park.rs:186-230`) and only when the job came from a URL fetch. | **Gap G1.** Report dead posts in bonnyread: capture `X-DNZB-Failure` (and `-Category`, `-Name`, `-Password`, `-MoreInfo`) in `Fetch`, persist them on the Download, and when `fail(reason ∈ UsenetMissingArticles/Gone)` fires, GET the failure URL through the indexer's tracker HTTP client (ACQ-114). Never use `regrab`: bonnyread's redownload lane (DLD-092/093) owns replacement. |
| P7 | NZB validation on the proxy path (`Indexers/UsenetIndexerBase.cs:21-24`). | Rejects HTML error pages served as NZBs. | NZBFast parse errors come back as `{"status":false,"error":...}`. | Already ACQ-131. |

### 1.2 autobrr

| # | Behaviour (file:line) | Problem | NZBFast equivalent | Recommendation |
|---|---|---|---|---|
| A1 | SAB action: `AddFromUrl{Url, Category}` → `mode=addurl` (`internal/action/run_sabnzbd.go:44`, `pkg/sabnzbd/sabnzbd.go:56-78`). No priority, nzbname or pp. **The HTTP status and `status:false` are never checked, so failures are logged as success** (`sabnzbd.go:89-104,160-167`; `run_sabnzbd.go:49`). The returned `nzo_ids` are only logged. | Fast feed-to-client push. | `addurl`. | **Replaced** by bonnyread's RSS → evaluation → `addfile`. Lesson for the adapter: NZBFast answers errors as HTTP 200 `{"status":false}` (api.md), so the adapter must check `status` on every call, and on `held[]` for addfile. |
| A2 | NZBGet `append` with priority 0, `AddPaused=false`, `DupeMode=SCORE`; checks the RPC error and that id > 0 (`pkg/nzbget/nzbget.go:98-163`). | Same. | NZBFast `/jsonrpc` facade; PPParameters only on the base64 path (`nzbfast-api/src/sabcompat.rs:2110-2210`). | **Do not use the JSON-RPC facade.** The native `/api` surface is richer. The `nzbname=<uuid>` marker replaces DLD-027's `*bonnyread=<uuid>` PP parameter. |
| A3 | Usenet releases come only from Newznab/RSS feeds (`internal/feed/newznab.go:120,136-141`, `internal/feed/rss.go:138-175`). The only Usenet definition is `generic_newznab.yaml:11` (`protocol: nzb`). IRC copies `nzb` verbatim into a `usenet|torrent` enum (`internal/announce/announce.go:132`), which is a latent mismatch. | n/a | n/a | bonnyread IRC ingest must map definition `nzb` → `usenet` (ACQ protocol enum), so a Usenet IRC definition doesn't turn into "torrent". |
| A4 | Size fallback downloads the `.torrent` and errors for Usenet (`internal/filter/service.go:764-773`, `internal/release/download_service.go:84-85`). | Size-less announces. | NZB byte totals (`Nzb::eager_bytes`, 0 when undeclared). | In bonnyread, a size-less Usenet release can get its size from the fetched NZB (sum of segment bytes) when the payload cache already holds it. It is a low-priority nicety. |
| A5 | `max_downloads` window, protocol-agnostic (`internal/domain/filter.go:33-80`). | Grab flood control. | none | Covered by grab budgets and delay policy. |

### 1.3 Cleanuparr

| # | Behaviour (file:line) | Problem | NZBFast equivalent | Recommendation |
|---|---|---|---|---|
| C1 | No Usenet client (`Cleanuparr.Domain/Enums/DownloadClientType.cs:6` enum only; `DownloadServiceFactory.cs:44-49` throws). | n/a | n/a | None. |
| C2 | Stalled/slow/metadata strikes are torrent-only (`Jobs/QueueCleaner.cs:195-232`, `Services/QueueRuleEvaluator.cs:32-140`). | Dead swarms. | NZBFast stall watchdog demotes a slow or dead-air job to `deferred` and re-queues it (`nzbfast-tasks/src/tasks/stall.rs`). `outage.rs` flags `server_*` activity. The health prober sinks red rows (`post_health_defer`). | **Gap G2.** DLD-054 defines `no_progress` for torrent and DDL only. NZBFast can stall a Usenet job indefinitely (a deferred row keeps waiting, and red rows sink rather than fail because `post_health_fail=false`). Add a seeded Usenet policy, `no_progress` 2 h → `fail(blocklist, search, remove_data)`, and have DLD-053 set Δ=0 when the queue row's `activity` is `server_refused\|server_capacity\|server_unreachable` (provider outage, not a dead post). Keep NZBFast `post_health_fail=false` so bonnyread's policy decides. |
| C3 | Failed-import strikes also apply to Usenet (*arr queue `importBlocked/importPending/importFailed`; `Arr/ArrClient.cs:122-186`). There are per-app thresholds, and force-import reconcile resets them (`ForceImportService.cs:105-160,250`). For Usenet, `IsPrivate` is always false, so `removeFromClient=true` (`QueueCleaner.cs:273-274`). | PVR imports stuck forever. | none (NZBFast only reports `password_required`/`unpack_blocked_by` on a `Completed` row). | **bonnyread owns it** (DLD-084 to 088 `import_blocked` classes plus the `import_blocked` policy). Map NZBFast `password_required=true` → `import_blocked(needs_password)` and `unpack_blocked_by` → `import_blocked(unsupported_archive)`, then notify (G3). Don't auto-fail. |
| C4 | Remove + blocklist + search via `DELETE /queue/{id}?blocklist=true&skipRedownload=true` then the Seeker (`QueueItemRemover.cs:88-116,231-258`, `Jobs/Seeker.cs:109-199`). | Replacement. | NZBFast give-up breaker uses the same *arr DELETE (`nzbfast-daemon/src/giveup.rs:509-710`). | bonnyread owns it (DLD-089 to 093). The give-up breaker stays off (§2). |
| C5 | Malware/content blocker is torrent-only (`Jobs/MalwareBlocker.cs:198-244`). | Fake releases with `.exe`/`.lnk`. | NZBFast `rename_junk` sweeps are for tidiness, not safety. | bonnyread checkpoint 1 (DLD-063) already covers NZB file subjects. Obfuscated NZBs defeat it, so checkpoint 3 (IMP-006) is the backstop. Note: NZBFast deobfuscates at settle, so the real names are known only at completion. |
| C6 | Download cleaner and seeding are torrent-only (`Jobs/DownloadCleaner.cs:102-176`). | n/a | NZBFast history retention never deletes files (`histstore.rs:1295-1306`). | DLD-104: after import, remove the history row with `del_files=1` (payload_owned=client). |

### 1.4 Unpackerr

| # | Behaviour (file:line) | Problem | NZBFast equivalent | Recommendation |
|---|---|---|---|---|
| U1 | Selects *arr queue records with `protocol ∈ protocols` and `status=completed` (`pkg/unpackerr/starrpoll.go:327-335`). Default protocols are torrent only (`apps.go:29`). Usenet is opt-in (`pkg/configdef/definitions.yml:656-668`). | Torrent RARs must keep seeding. | n/a | **Nothing Usenet-specific becomes redundant.** It never ran for Usenet by default. |
| U2 | Starr-path whitelist `.rar .r00 .zip .7z .7z.001 .gz .tgz .tar .tar.gz .bz2 .tbz2`; no ISO (`handlers.go:182-192`). | | NZBFast extracts RAR 1.5-7, 7z and zip in-stream, and nests to depth 5. Disk ladder for SFX, `.z01`, `.001` and resumed jobs (engine.md §2.6). | bonnyread DLD-068 `auto` + NZBFast `Caps.Unpacks=true` → no bonnyread extraction for Usenet. **But** keep the xtractr pass reachable for Usenet in `always` mode, for two cases: nesting beyond depth 5 (the job completes still packed) and `unpack_blocked_by` archives. Both arrive as `Completed`. |

### 1.5 Kapowarr and Jackett

| # | Finding | Recommendation |
|---|---|---|
| K1 | Kapowarr has no Usenet, SAB, NZBGet or newznab support. The only mention is a "future usenet" comment (`backend/base/definitions.py:583-587`). Download types are DDL=1 and TORRENT=2 (`:504-508`). | Comics over Usenet are a **new** capability in bonnyread. The NZBFast adapter needs a comic category. Comic archives (`cbz`/`cbr`) must not be treated as archives (DLD-066); NZBFast in-stream extraction of an outer RAR that holds `.cbr` files is fine. Check that `rename_junk`/`auto_rename` are off, since comics are "None" base and are not swept anyway. |
| J1 | Jackett is torrent-only. `BaseNewznabIndexer` is abstract with no subclass (`src/Jackett.Common/Indexers/Feeds/BaseNewznabIndexer.cs:16`). | No Usenet impact. |

---

## 2. NZBFast overlapping features: who owns what

Legend: **B** = bonnyread owns it; **N** = NZBFast owns it; **Off** = disable it and verify with `get_config` at adapter start; **X** = exploit it.

| Feature (NZBFast file) | Default | Overlaps | Verdict | Detail / gaps |
|---|---|---|---|---|
| Built-in indexer + newznab facade (`nzbfast-api/src/sabcompat/newznab.rs`; `/getnzb` `http.rs:674`) | off (opt-in groups) | Acquisition (Prowlarr role) | **Off by default; optional X as a plain Newznab indexer** | If the user enables header indexing, add it as an ordinary `newznab` driver indexer (ACQ-017). It needs no special code, only a preset entry (ACQ-020). It serves the local index only: tv and movie search, with music and books empty. Caveats: `/getnzb` synthesises NZBs from headers, so the ACQ-088 grouping key (title+size) may not match real indexer copies, and the NZB carries no X-DNZB headers. Use the NZB key, not the full key, for this indexer credential. |
| External pull search (`indexer_search`/`indexer_grab`, `api/index/pull.rs`) and `addnzblnk` | none configured | Acquisition | **Off** | Keep NZBFast's `indexers` list empty, so no second consumer spends the user's indexer quota outside bonnyread's budgets (ACQ-065). |
| `alt_hunt` / spares / `alt_auto_switch` (`hunt.rs`, `spare.rs`, `altcand.rs`) | spares only for NZBFast's own grabs; auto-search off | Redownload lane (DLD-092) | **Off (already inert)** | Hunt never runs for `is_arr_origin` (`nzbfast-daemon/src/hunt.rs:463,633`). bonnyread's UA gives `arr:bonnyread` (`origin.rs:147-176`). Still set `alt_auto_search=false` explicitly. Idea to borrow, not a call to make: NZBFast's spare admission test rejects a replacement that shares message-ids with the failed post (`spare.rs:126`). bonnyread could compare NZB message-id sets (from the payload cache) before regrabbing, so it doesn't pick a re-index of the same dead post. That fits EVL-058 blocklist identity (`(indexer,guid)` misses cross-indexer copies). |
| FailureLink report/regrab (`daemon_park.rs:186-230`) | off | Blocklist + indexer reporting | **Off; B implements reporting (G1)** | It is inert anyway: it needs `X-DNZB-Failure` from an NZBFast-side fetch (`fetch.rs:386-387`), and bonnyread uses `addfile`. |
| Auto-retry (M32, `job_fail.rs:91-107`) | 20 min, once | Failure handler | **B; set cooldown 0** *(the design proposes the opposite default, N owns with `RetryPending`; see Q8)* | Otherwise a `Failed` row with `auto_retry_at` can come back under the same `nzo_id`. That races DLD-089 and the DLD-104 removal. If it is kept on, the adapter must treat `Failed && auto_retry_at != null` as still `downloading`. |
| Auto-heal (`heal.rs`, `healauto.rs`) + `.nzbfast.manifest` | manifest on, heal_auto off | Library integrity (none in bonnyread) | **Off for heal_auto; manifest ignored** | healauto only scans NZBFast's out_dir, which bonnyread empties after import. Importer: ignore `.nzbfast.*` (IMP extras filter). Future X: a manual "repair this library file" action could call `heal_offer`/`heal_start` if the library path is visible to NZBFast and the manifest was imported alongside. Leave that out of scope. |
| Give-up breaker (`giveup.rs`) | off (threshold 0) | DLD-093 recurrence guard | **Off** | It calls Sonarr/Radarr `/api/v3` to unmonitor and blocklist. Never register bonnyread in `arr_instances`. It is doubly inert with `nzbname=<uuid>`: `target_keys(parse_release(name))` comes back empty (`giveup.rs:790-793`). |
| Watchlist, list sources (Plex), RSS rules, expectation oracle (`watchlist.rs`, `listsrc.rs`, `rss.rs`, `tasks/expected.rs`) | empty | Library monitoring, import lists, RSS loop | **Off** | These are a second grab engine. `watchlist.upgraded` **deletes the superseded copy**. Keep the lists empty. The adapter health check should warn if `watchlist`/`feeds` are non-empty on a bonnyread-managed instance. |
| predb feed / seed (`predb_seed.rs`, `daemon_predb.rs`) | off | Parser / identity | **Off** | It is index-side only. Separately, `identity_lookup` (srrdb/xREL/predb at finalize, **on**) must be off: it drives `auto_rename` and makes third-party calls. `identity_imdb` on history rows could be an X hint for IMP matching when a user opts in. Default off. |
| Poster wall (`api/wall.rs`) | UI (indexer feature) | Library UI | **Off / ignore** | It catalogues Usenet headers, not bonnyread's library. No integration. |
| Stream / `/preview/probe` / `/preview/media` / `stream_token` (`http.rs:94-360`, `api/playback.rs`) | on | none in spec | **N, optional X later** | `/preview/probe/<id>` gives the real container, codecs and HDR mid-download. It could feed an early "quality mismatch" abort, the same facts as `media.mismatch`. Byte-serving `/stream` is **unauthenticated** (api.md). Flag this in the deployment docs (13-deployment): don't expose NZBFast's port. Library mode (`library_cats`) must never overlap bonnyread categories. |
| `media` facts on rows (`mediadisk.rs`, `mediaprobe/facts.rs`) | on | Import quality verification (mediainfo) | **X** | Read `media.mismatch` at completion. It can pre-fill the IMP probe or reject early (e.g. a "2160p" name that is really 1080p). It is advisory; bonnyread's own probe is still the authority. |
| `nzb_preview` (`api/queue/preview.rs`, `postprobe.rs:160-192`) | available, full key | Evaluation (none today) | **X, advisory only** | See §3. |
| STAT health prober on queue rows (`tasks/health.rs`) + `post_health_defer` + `post_health_fail` | on / on / off | Download policies | **N annotates; B decides** | The prober **sits out while any download is active** (`tasks/health.rs:28-37`, `download_idle`), so rows queued behind a running job are usually unprobed. Use `health.bucket=red` / `completable=no` on a queued row as a policy condition (new `usenet_unhealthy`: fail after N min when red and the row has not started). Keep `post_health_fail=false` so the failure is bonnyread's typed decision (DLD-004/055), not an opaque NZBFast Failed. `post_health_defer` reorders the queue: it is acceptable, but it means NZBFast order ≠ bonnyread priority. |
| `preflight_verdict` (10% STAT sample before start, `prestart.rs:265`) | off | Same | **Optional N** | If enabled, the failure comes back as `FailKind::preflight`. Map it → `UsenetMissingArticles`, blocklist and search. It is cheap and worthwhile on metered block accounts. |
| Dupe detection (`dupe.rs`, `job_dupe.rs`) | pause / smart; cannot be disabled | Evaluation's upgrade decision | **B; neutralise** | `nzbname=<uuid>` gives no smart key (`dupe.rs:88-90`), and `dupe_scope=exact`. The message-id twin check (`dupe_post_collision`) still applies. The adapter must treat any `held[]` id in the addfile reply as `failed(DuplicateRejected)`. |
| Renaming / junk / Smart Folders (`naming.rs:403-750`) | **on** | Import | **Off (critical)** | `auto_rename`, `rename_junk`, `rename_media_only`, `rename_from_nzb`, `identity_lookup` all false, and the Smart Folder list empty. Not origin-gated. The adapter must re-assert these on each start and raise a health issue on drift (DLD-025). |
| Retention insurance (`insurance.rs`) | off | Delay policy | **X, later (G4)** | For a Usenet grab held by a delay policy, bonnyread could `addfile priority=-2` (paused, "insured"). With `insurance_cap_gb>0`, NZBFast banks the bytes quietly, and commit is an unpause. That turns delay-policy latency into near-zero import time, and bonnyread deletes the row if a better release wins. It changes DLD-013 ordering, so it needs its own spec item. |
| Early file publish (`earlyfile.rs`) | off | Per-file import | **Skip** | It needs a move destination and plain (non-archive) files, and it has no event. Low value. |
| `queue_finished_action`, `refeed_nzb`, `move_completed` | none/off/empty | Import, platform | **Off** | As engine.md §11. |

---

## 3. `nzb_preview` as a pre-grab health check in evaluation

What it gives: `{bucket green|amber|red, completable yes|with-recovery|doubtful|no, per_server[], age_days, recovery{...}}` for an NZB, with nothing enqueued.

Hard limits, all from the code:
- `Err("downloading")` whenever any download is active (`postprobe.rs:168-170`). On a busy install that means most of the time.
- One probe daemon-wide, 25 s ceiling. The loser gets `checked:false, reason:"busy"` (`preview.rs:17-24,40`).
- Only 8 articles are STATted, plus an escalation pass (`health.rs:43`; `postprobe.rs:178-189`).
- The NZB bytes are needed, so every probed candidate spends a `grab` budget ticket (ACQ-127 step 2), and many indexers count NZB downloads against daily caps.
- It opens its own connection per server (`tasks/health.rs:34`). On a connection-capped account it contends with nothing only because it refuses while downloading.

Recommendation:
- Don't add it as an evaluation rejection or a ranking key. EVL results must stay deterministic and I/O-free.
- Add it instead as an optional **post-decision, pre-submit** step in `download.submit` (DLD-013, between step 1 Fetch and step 5 Add):
  - The payload is already fetched, so no extra grab is spent.
  - If `checked && completable=no`: fail the Download `grab_unavailable` (DLD-015), blocklist it and trigger a redownload.
  - `busy`/`downloading`/`no_answer` count as unknown and the submit proceeds.
- Optional P2: for **interactive search**, a "check availability" button on the top N Usenet results, which spends N grab tickets and is shown to the user.
- Cache the verdict per `(indexer, guid)` for 1 h, matching NZBFast's `RECHECK_AFTER_SECS=3600`.

## 4. Spec changes this implies

- **DLD-027**: replace the SABnzbd and NZBGet rows with one `NZBFast` row: native `/api` addfile, marker `nzbname=<uuid>`, `Unpacks`, classified by `fail_kind`/`fail_hint` tokens rather than text (DLD-005 becomes much simpler). Decide whether the Usenet blackhole survives. The decision says "only NZBFast"; blackhole is not a Usenet client, but flag it.
- **DLD-029**: add SABnzbd, NZBGet, NzbVortex, Pneumatic and Usenet Download Station to the MUST NOT list.
- **DLD-036 (G3)**: Usenet complete = history `status=Completed`, `move_pending=false`, `password_required=false`, `unpack_blocked_by=""`. `Failed` with `auto_retry_at` set counts as not terminal.
- **DLD-054/059 (G2)**: add a Usenet `no_progress` policy and an optional `usenet_unhealthy` condition (health red + not started).
- **DLD-104**: `mode=history&name=delete&del_files=1`, and keep `arr:` origin so the Completed→Failed "storage deleted" flip stays suppressed (`history.rs:882-889`).
- **ACQ §13 (G1)**: capture X-DNZB-* headers and add a `report_failure` action that uses the indexer's HTTP client.
- **IRC ingest**: map definition `protocol: nzb` → `usenet` (autobrr A3).
- **New adapter start-up assertion**: `get_config` must show the renaming/junk/identity/watchlist/feeds/indexers/giveup/alt/refeed/move/finish_action values from engine.md §11. Drift raises a health issue.
- **13-deployment**: NZBFast `/stream` byte-serving is unauthenticated and its listener binds `0.0.0.0:6789` by default. Bind it to localhost or a private network.

## 5. Corrections to docs/analysis

- **prowlarr.md**
  - L162: the grab limit applies only on `/{id}/download`, not on UI grabs.
  - L163/L551: add that the 301 leaks the indexer URL and key, that the proxy link carries Prowlarr's own key, and that the raw URL is stored in History.
  - L74/L317-318: manual Newznab grabs use `AddFromLink`, so NzbVortex, UsenetBlackhole and DownloadStation fail on them (Redirect is forced by migration 043).
  - L182: grab counts include failed grabs.
  - Missing: there is no X-DNZB or failure reporting.
- **autobrr.md**
  - L300: SAB sends no priority, NZBGet hard-codes 0, and SAB errors are ignored.
  - L279-281: the size fallback fails for Usenet.
  - L10/L655: Usenet comes from feeds only, and the NZB URL is handed to the client rather than downloaded.
  - L137/L375: the `nzb` vs `usenet` mismatch on the IRC path.
  - L587: the clients are add-by-URL plus a version check only.
- **cleanuparr.md**
  - L10/L206: force-import and strike reset also apply to Usenet.
  - L205: for Usenet, IsPrivate is always false, so removeFromClient is true.
  - L248: the malware blocker skips non-torrent records.
  - L357: Usenet LazyLibrarian snatches are dropped.
- **unpackerr.md**
  - L116/L333/L365: the Starr whitelist excludes ISO and tar.xz.
  - L291: selection ignores trackedDownloadState.
  - L316: wrong citation; the usenet strings are in `definitions.yml:656-668`.
  - Line drift at L86, L101, L137 and L141.
- **kapowarr.md, jackett.md**: accurate.
