# NZBFast — Codebase Analysis

Source: `submodules/nzbfast` (commit `370da77`, 2026-09-26, "nzbfast public snapshot (from private …)"), version `1.7.1` (`crates/nzbfast/Cargo.toml:3`). All paths are relative to `submodules/nzbfast/`. Abbreviations: `daemon/` = `crates/nzbfast-daemon/src/`, `api/` = `crates/nzbfast-api/src/`, `core/` = `crates/nzbfast-core/src/`, `tasks/` = `crates/nzbfast-tasks/src/`, `engine/` = `crates/nzbfast-engine/src/`, `serve/` = `crates/nzbfast/src/serve/`. **(inference)** marks a conclusion drawn from the code rather than stated in it.

**License:** GPL-3.0-or-later (`LICENSE`, `COPYRIGHT.md:1-12`, workspace `license` in `Cargo.toml`). It moved from GPL-2+ because of Apache-2.0-only dependencies (`ring`, `rpassword`, `rtoolbox`; `COPYRIGHT.md` "Why version 3"). The unRAR §7 exception was retired after v1.0.2; RAR is now the clean-room `rars` crate.

Unlike the other reports, NZBFast is **not** something bonnyread replaces. It is the Usenet download client bonnyread will drive over HTTP, so §11 is "Integration notes for bonnyread" instead of rewrite notes.

---

## 1. Overview

**Purpose:** a Usenet (NZB) downloader that exposes a SABnzbd-compatible API (and an NZBGet JSON-RPC facade) so the *arr apps can use it as a drop-in SABnzbd. Its selling point is a one-pass pipeline: articles are yEnc-decoded with SIMD, PAR2-verified in-stream, and RAR/7z/zip archives are extracted *while downloading*, writing straight to the final path with no `incomplete/` folder and (for most shapes) 1× disk (`README.md`, `docs/ARCHITECTURE.md` §3-§6). Around the downloader it has grown a large set of acquisition features: a built-in newsgroup indexer with a Newznab facade, a watchlist auto-grabber, RSS rules, a poster wall, streaming/preview, library repair ("heal"), and an alternate-release hunter.

| Item | Value |
|---|---|
| Language | Rust, edition 2024, workspace of 14 crates (`Cargo.toml:1-50`); `rust-toolchain.toml` pins the toolchain. |
| Frontend | Hand-written HTML/JS dashboard embedded in the binary (`web/`, `dashboard.html`, `wall.html`), 28 UI languages (`web/i18n/`). No SPA framework. |
| Size | ~897k lines of Rust under `crates/` (754k under `*/src/`, which includes inline test modules); `vendor/` adds ~151k (rars, tiny_http, lzma-rust2, sevenz-rust2). ~8,400 `#[test]`/`#[tokio::test]`. |
| Persistence | No database for core state. Append-only JSONL in `<config dir>/.spool/` (`queue.jsonl`, `history.jsonl`) plus `settings.json`, server list in `config.json`/`config.local.json`. SQLite (`index.db`) only for the optional indexer. |
| Process model | One stateful daemon per data dir, guarded by an advisory lock `.spool/serve.lock` (`serve/startup.rs:407-470`). Tokio for the engine; the HTTP server is a vendored `tiny_http` with 8 worker threads (`serve/http.rs:1345-1370`). |
| HTTP | Single listener, default `0.0.0.0:6789` (`crates/nzbfast/src/lib.rs:711-723`). One `/api?mode=` endpoint serves SAB modes and native modes alike. No OpenAPI spec, no API version, no WebSocket/SSE. |

**Crate layout** (layering enforced in CI by `tools/modgraph.py --serve --check`; header of `daemon/lib.rs`):

| Crate | src LOC | Role |
|---|---:|---|
| `nzbkit-base` | 175,826 | Primitives: NZB parse, yEnc scalar + SIMD (vendored C++ rapidyenc), NNTP client, live PAR2 verify, PAR2 parse/repair/create (GF16), pwrite disk layer, memory budget, RAR/zip/tar/7z headers, release-name parser, categories. |
| `nzbkit` | 187,421 | Engine library: connection pool and pipelining (`pool/`), in-stream extractor (`extract/`), article journal, SQLite indexer (`index/`), media probe, Spotnet. |
| `nzbfast-core` | 34,185 | Failure classes (`failkind.rs`), atomic persistence (`persist.rs`), settle manifest, post-health, SSRF-safe HTTP (`netfetch.rs`), notifications (`notify.rs`), SAB config import, child-process sandbox. |
| `nzbfast-unpack` | 60,615 | Disk extraction ladder, repair drivers, naming/filing/cleanup (`smart*`), split-join, SFX, password unlock. |
| `nzbfast-meta` | 20,175 | Indexer scan, poster wall, watchlist, RSS, Newznab/nzbindex clients, Plex list source. |
| `nzbfast-engine` | 43,704 | `get/`: fetch → decode → settle → tail pipeline (`get_with_progress`, `engine/get/mod.rs:344`). |
| `nzbfast-daemon` | 115,342 | `Daemon` state, job model, queue/history stores, settings, park/retry/dupe/hunt/heal/mover/hooks. |
| `nzbfast-tasks` | 24,202 | Background lanes: download runner, stall watchdog, tuner, health prober, indexer lanes, enrichment, watch folder. |
| `nzbfast-api` | 43,228 | HTTP request layer: `/api` JSON, SAB facade (`sabcompat.rs`), NZBGet JSON-RPC, dashboard pages, preview/remux. |
| `nzbfast` (bin) | 12,944 | CLI (clap), `serve` startup, HTTP router; 111k LOC of integration tests in `tests/`. |
| `nzbfast-ffi`, `nzbtray`, `parfast`, `postfast` | — | iOS C-ABI staticlib; Windows tray launcher; par2cmdline-compatible CLI; test-layout/NZB generator used as a round-trip oracle (not a user uploader, `crates/postfast/src/lib.rs:1-26`). |

**Feature flags:** default `["indexer","dashboard"]` (`crates/nzbfast/Cargo.toml:265-294`). `--no-default-features` builds a "slim" engine without indexer, SQLite, Spotnet, enrichment or dashboard; Android and iOS use it. Released binaries and images are the default build.

**Key dependencies:** tokio, rustls (+ webpki-roots, aws-lc-rs/ring), quick-xml, rusqlite, rayon-core, ureq, clap, tracing, argon2, `rars` (pure-Rust RAR 1.5-7), sevenz-rust2, lzma-rust2, rsa/aes/hmac. External `unrar`/`par2` are optional fallbacks only (`prefer_external_unrar`), run through the sandbox (`core/sandbox.rs`).

---

## 2. Domain model

The only entity is the **job** (`Job`, `daemon/job.rs:44-860`), keyed by `nzo_id`. There are no series/movie entities in the download path; the indexer and wall have their own SQLite schema that is out of scope here.

**`JobState`** (`daemon/job.rs:4-12`): `Queued`, `Downloading`, `Finishing` (tail in the post-processing lane), `Completed`, `Failed`. On restart `Downloading`/`Finishing` restore as `Queued`. Everything else is flags on the job:

| Group | Fields |
|---|---|
| Identity | `nzo_id` (`SABnzbd_nzo_nzbfast{N}`), `name`, `category`, `origin` (`dashboard`, `arr`, `arr:<ua-token>`, `watchlist:…`, `rss:…`, `spare`, `hunt:…`, `url`), `nzb_path` (spool copy), `pp_params` (NZBGet PPParameters), `duplicate_key`/`dupe_key`. |
| Scheduling | `priority` (SAB −2…2, plus `DUPE_PRIORITY = −3`), `paused`, `suspended`, `deferred` + `defer_reason`, `repair_deferred`, `demote`, `held_for` (held duplicate/spare of another row), `insurance`, `library`. |
| Paths | `out_dir` (final directory; SAB `storage`/`path`), `replaces` (publish-over-previous), `early_published`. |
| Post-processing | `finalizing` (persisted; `job.rs:107`), `password_required` (`:499`), `unpack_blocked_by` (`:528`), `archive_shape`, `bad_blocks`, `identity_name/imdb/src`, `media` (probed facts). |
| Mover | `move_pending`, `move_failed`, `move_split`, `move_attempts`. |
| Failure | `fail_message` (English), `fail_code: Option<FailKind>`, `fail_detail`, `retries`, `auto_retry_at`, `auto_retry_why`, `tombstone`, `delete_status`, `hidden`. |

**`FailKind`** (`core/failkind.rs:45-63`): tokens `missing|transport|unrepairable|preflight|gone|local`. It is derived **mostly from the English message prefix** (`fail_kind`, `failkind.rs:426-444`); a typed code exists only for transport errors. `transient()` = MissingArticles, Unrepairable, Transport (`failkind.rs:79-84`). `fail_hint` (`servers|retention|nopar2|corrupt|shortpost|stale|deleted`) and `fail_action` (`password|space|servers|retention|search|path|retry`) map a failure to a UI remedy (`failkind.rs:188-258`).

**SAB status words** (derived, not stored):
- Queue slot (`api/sabcompat.rs:751-783`): `Paused`, `Downloading`, `Verifying`/`Repairing`/`Extracting` (tail phase while the record is still downloading), `Moving` (`Finishing`, or Completed-not-yet-parked, tail tokens `finalizing|unlocking|identifying|renaming|scripting|indexwait`), `Queued`.
- History row (`sab_history_status`, `daemon/history.rs:926-933`): `Moving` if Completed with `move_pending`, `Completed`, `Failed`, else `Queued`. Folded with the storage-deleted flip (`history.rs:937-948`): a Completed row whose `out_dir` has vanished (and whose parent still exists) publishes as `Failed` — **except for `arr`-origin rows** (`storage_deleted_candidate`, `history.rs:882-890`).

**Persistence:**
- Queue store `.spool/queue.jsonl` (`daemon/queuestore.rs:1-40`): one compact JSON line per mutation, last line per `nzo_id` wins, `{"deleted":true}` tombstones, a `{"next_id":N}` control line for the id counter, torn-tail tolerant, compacted when over half the lines are dead. `save_queue` is **durable before it returns** (append + fsync). Migrated one-way from the legacy `queue.json`.
- History store `.spool/history.jsonl`, same shape (`daemon/histstore.rs:1-27`). Unlimited by default (`history_keep_count`/`history_keep_secs` = 0); a one-minute sweep enforces caps; retention never deletes files (`histstore.rs:1295-1306`).
- Queue↔history moves are ordered by a `move_seq` counter so a crash between the two writes resolves to one winner (`daemon/moveseq.rs`, `move_winner`; fault tests in `persist_fault_tests.rs`, `storecut.rs`).
- Restart restore (`daemon/job.rs:2872-2960`): a Completed job still flagged `finalizing` becomes **Failed** (`FailKind::Local`, "post-processing was interrupted by a restart…", `job.rs:2895-2918`), so it is never imported half-renamed. Files are left on disk.
- Article journal `.nzbfast.journal` in the job dir, bound to the NZB by MD5, records where each article's bytes went so a resume skips them (`crates/nzbkit/src/journal.rs`). A resumed job uses the disk unpack ladder, not one-pass.
- `settings.json` via `persist::write_atomic` (tmp + rename) with a `.bak` (`core/persist.rs`). Provider passwords are obfuscated (`obf1:` XOR-hex), not encrypted (`crates/nzbkit-base/src/config.rs:855-990`).

---

## 3. Feature areas

### Add → queue (`daemon/daemon_enqueue.rs:105-570`)
1. **Id minting.** `mint_nzo_id` (`daemon_enqueue.rs:135-144`) returns `SABnzbd_nzo_nzbfast{counter}`. Clients cannot supply an id; the only caller passing one is orphaned-spool recovery (`daemon_enqueue.rs:161-168`). Ids are prefix-ambiguous (`…nzbfast1` is a prefix of `…nzbfast12`), so match exactly. The id is kept across `retry` (`api/api/queue.rs:1873-1878`) and restart.
2. **Identity.** `resolve_add_identity` (`:963-1090`): name from `nzbname` or filename (`.nzb` stripped, `{{password}}` split off), password from the add, the name, or `<meta type="password">`. Empty `cat` is inferred from NZB meta or newsgroups. **A Smart Folder rule can override even an explicit `cat=`** (`:1051-1054`). Category sanitised to one path component; unknown categories are auto-registered and persisted (`daemon/daemon_cats.rs:131-161`).
3. **Pre-queue script** (`daemon/prequeue.rs`): SAB contract; may rename, recategorise, reprioritise or reject (reject files the job to history as Failed).
4. **Spool copy** `.spool/<nzo>-<stem>.nzb`; category default priority applied when priority is −100.
5. **Output dir fixed at add time:** `<out_root>/<cat dir>/<stem>` with collisions climbing `.2`, `.3` (`choose_out_dir`; `DirClaim` Free/Active/Payload/Occupied, `daemon/job_publish.rs:99-228`). A `Payload` claim (our own completed copy of the same stem) sets `replaces`, and finalize publishes the new payload over the old one via aside-and-rename.
6. **Duplicate check** (below), then publish to the queue store under `add_lock`.

**No idempotency key.** Re-submitting the same NZB mints a new `nzo_id`; only the dupe ladder can catch it.

### Duplicate detection (`daemon/dupe.rs`, `daemon/job_dupe.rs`)
- **Smart key** (`dupe_key`, `job_dupe.rs:59-196`): `title/sNeM` (SxxEyy or NxNN), dated `title/YYYYMMDD <tail>`, or movie `title/YYYY [identity tail]`; quality, codec, group and language are stripped. **Exact key** (`exact_dupe_key`, `:46`): whole flattened name. PROPER/REPACK/RERIP never collide (`dupe.rs:60`). A release the user deleted recently is exempt (`dupe.rs:73-80`).
- Scope: live queue plus **Completed** history for the name arm (`dupe.rs:98-122`), plus a same-post (message-id set) arm that checks **queue rows only** (`dupe_post_collision`, `dupe.rs:274-304`).
- Settings: `dupe_scope` = `smart` (default) | `exact`; `dupe_action` = `pause` (default) | `discard` | `fail` (`daemon/settings_apply.rs:366-381`; defaults `serve/startup.rs:1370-1371`). **There is no "off".**
- `pause`: queued paused at priority −3 with `held_for` and label `DUPLICATE` (`ALTERNATIVE` when held for a row); auto-promoted only if the original fails. `discard`: add refused with an error. `fail`: filed straight to history as Failed.
- `addfile`/`addurl` always pass `allow_dupe=false` / `DupeExempt::Nobody` (`api/api/queue.rs:1337,1421`; `api/sabcompat.rs:2161`). Only `addnzblnk`, `indexer_grab` and `spot_grab` honour `dupe_ok=1`.
- The `addfile` reply flags a hold only through `held: [id]` (`api/api/queue.rs:1366-1369`); with `stream=1` the reply has no `held` key.

### Pick, fetch, decode
- `download_guards` (`tasks/tasks/runner.rs:163-495`) holds the queue when free space < `min_free` (default 2 GB), the post-processing lane is full (`postproc_jobs`, default 2), no server is enabled, offline mode is on, or the quota is spent (only Force runs then).
- `pick_job` (`daemon/daemon.rs:2676-2730`): priority, then FIFO; deferred jobs only when nothing else is runnable; Force (2) runs while paused. **One job downloads at a time**; job N's tail overlaps N+1's download, and a prefetch sidecar can use idle servers (`tasks/tasks/sidecar.rs`).
- Pre-start arms that end a job without downloading (`tasks/tasks/worker/prestart.rs`): library-mode `.strm`, `post_health_fail` (off by default), opt-in 10% preflight STAT sample.
- Pool (`crates/nzbkit/src/pool.rs`): N pipelined connections per server; server tiers `level` (fill/backfill), `group` (backbone mirrors share 430s), `retention_days`, `block_bytes`/`block_account`, `bind_ip`, `socks5` (`crates/nzbkit-base/src/config.rs:136-190`). Connection counts are auto-tuned (`core/conntune.rs`, `tasks/tasks/tuner.rs`).
- Decode: SIMD yEnc + CRC32 per article, `pwrite` at the final offset into preallocated files (no assembly pass). Live PAR2 block verify (`verify_mode` `full|fast|lean`, default fast).

### Extraction in-stream (`crates/nzbkit/src/extract/`, `vendor/rars`)
- The offset-0 article is sniffed; stored RAR/7z/zip spans are written straight into the inner file, compressed and encrypted RAR 1.5-7/7z/zip decode through a frontier buffer. Nested archives unwrap up to depth 5; beyond that the inner archive is left packed and the job still completes.
- Falls back to the on-disk ladder (`crates/nzbfast-unpack/src/unpack.rs`) for RAR 1.3/1.4, SFX, spanned `.z01`, header-less `.001` runs, **any job resumed after a restart**, and sets demoted for memory budget or bad CRC. Those need roughly 2× (nested ~3×) space (`unpack_space_needed`, `daemon/job.rs:2382-2402`). There is **no per-job space reservation**; the estimate only drives UI warnings.
- Passwords: job password → `passwords.txt` → remembered per-site/poster winners (`daemon/job_finalize.rs:126-205`). `password_prompt` = `now|done|never` (default `done`).

### Settle, repair, finish
- Settle computes damage; repair ladder is in-memory → disk → RAR recovery record, fetching missing recovery volumes as needed (`engine/get/settle*.rs`). Long repairs can be deferred once back to the queue.
- **Deobfuscation at settle is always on:** real names from PAR2 FileDesc, SFV/MD5 sidecars, contested yEnc names, par2-of-par2 chains (`engine/get/sfvname.rs`, `yencname.rs`, `latesets.rs`).
- On failure the unverified payload is renamed `*.nzbfast-partial` "so nothing imports them" (`engine/get/tail/disposition.rs:77-134`).

### Post-processing lane (`daemon/postproc.rs:803 run_tail`; `finalize_completed_gen`, `daemon/job.rs:1394-1735`)
Order: persist `finalizing=true` (if that write fails, post-processing is skipped, files are left untouched and `unpack_blocked_by` is set to "post-processing skipped…", `job.rs:1545-1553`) → retire journal → `finalize_payload` (`daemon/job_finalize.rs:72`): publish-over-previous, unlock encrypted archives, unsupported-archive detection (`unpack_blocked_by`), identity resolve (network, on by default), `smart::cleanup` (`par_cleanup`, `cleanup_exts`), `finalize_names` → set `move_pending` if a move destination applies → manifest write → **post-processing script awaited** (`run_post_job_hooks_before_park`, `daemon/hooks.rs:143-200`) → `park_gen`.

**Password outcome:** a job whose archives stay locked finishes **Completed** with `password_required=true`, `fail_message="password required to unpack"` (unless `password_prompt=never`, where `fail_message` stays empty) and the archive still packed (`daemon/job.rs:1640-1652`). The SAB status word is still `Completed`. `unpack_blocked_by` names a *sidecar* archive left packed (today: zips); a zip that *is* the payload fails the job instead (`job.rs:515-528`).

### Naming and cleanup (`daemon/naming.rs:403-750`)
- Classifies the name into Movie/Tv/None; with a None base it may reclassify from the payload's own release stem (`:409-424`), and with `auto_rename` adopt a stem the set proves (`:425-437`).
- For Movie/Tv only: `rename_junk` (**on**) deletes par2/nzb/sfv/nfo/samples, never video or subtitles; `rename_media_only` (off) keeps only media.
- Then one of: `tv_sort` (Smart Folder rule) → `Show/Season NN`; `rename_from_nzb` → folder and biggest file renamed after the .nzb (not gated on `auto_rename`); `auto_rename` (**on**) → TV files renamed in place, film **folder moved** to `Title (Year) [tags]` (`rename_movie`, `:665`), or obfuscated audio/video renamed; otherwise nothing (`naming.rs:634-700`).
- No origin gate: this runs for *arr jobs too. `out_umask` applied to the final dir and parents.
- `par_cleanup` (**on**) removes `.par2` after the manifest is written, for all kinds (`job_finalize.rs:286`).

### Park → history (`daemon/daemon_park.rs:943 park_gen`, `park_file_terminal` `:1239-1298`)
Order: `move_seq` stamp → remove from queue → arm auto-retry if eligible → push to history → `history_publish` → `life_emit_parked` (`job.repaired`, `job.completed` or `job.failed`) → retention → `mover_enqueue` if a move is owed. On final failure the best held alternative is promoted; on success held spares and same-post twins are dropped.

### Mover (`daemon/mover.rs`)
`move_completed` (global) / `move_completed_cats` (per category) relocate a finished job **after** it is filed to history. The row reads `Moving` until `move_pending` clears (issue #59, `history.rs:913-930`). Same filesystem = rename; cross-device = staged beside the destination and published whole; name collisions keep the existing file and land ours as `name (n)` (`crates/nzbfast-unpack/src/smart/movetree.rs:284-299`). A failed move reads `Completed` again with `storage` = source path. `write_through` downloads straight into the destination (default off).

### Auto-retry (M32; `daemon/job_fail.rs:91-107`, `daemon/daemon_park.rs:855-905`)
Eligible when: cooldown > 0 (default `auto_retry_mins=20`, `crates/nzbfast/src/lib.rs:1504`; env `NZBFAST_AUTO_RETRY_SECS`), state Failed, transient kind, the post not proven stale, `retries==0`, not library, not `password_required`, not tombstoned or demoted. **Origin is not consulted**: *arr jobs are retried too. Transport failures use `min(cooldown, 120 s)` (`SHORT_RETRY_SECS`, `job.rs:2425`). Exactly one automatic retry. Meanwhile the history row reads plain `Failed` with `auto_retry_at`/`auto_retry_why` set; the retry re-queues under the **same `nzo_id`** and emits `job.retried`. The failure report, FailureLink re-grab and held-duplicate promotion are skipped for a failure that will be auto-retried (`post_job_plan`, `job_fail.rs:120-126`).

### Health, spares, hunt, give-up
- **Post-health prober** (`tasks/tasks/health.rs`, `daemon/postprobe.rs`): STATs a sample of each queued job's articles; on by default, annotation only; `post_health_defer` (on) sinks unhealthy rows; `post_health_fail` (off) fails them.
- **`nzb_preview`**: the same probe over a POSTed NZB with no enqueue; one at a time, 25 s ceiling, 32-entry cache (`api/api/queue/preview.rs`).
- **Spares** (`daemon/spare.rs`): extra NZBs from nzbfast's *own* searches, held paused at −3 with origin `spare`; `alt_hold_count` 2, `alt_auto_switch` **on** (`daemon/altcand.rs:136-142`). *arr jobs never have spares.
- **Hunt** (`daemon/hunt.rs`): searches the local index and configured external indexers for a replacement after a terminal verdict; `alt_auto_search` off. **Both the automatic hunt and the manual `alt_hunt`/`alt_hunt_pick` refuse *arr-origin jobs** (`hunt.rs:463`, `:633`; manual path via `hunt_gates(…, Trigger::Clicked)`, `:1716`).
- **Give-up breaker** (`daemon/giveup.rs`): after `arr_giveup_threshold` final failures per target (default 0 = off) it calls Sonarr/Radarr v3 to unmonitor and blocklist (§4, §9).

### Other features (summary)
Heal/library repair from `.nzbfast.manifest` (`heal.rs`, `healauto.rs`; `write_manifest` on, `heal_auto` off); retention insurance (`insurance.rs`, `insurance_cap_gb` 0 = off); streaming `/stream`, `/m3u`, `/preview/*`, library mode `.strm` (`daemon/stream.rs`, `api/preview.rs`); media probe facts on rows (`crates/nzbkit/src/mediaprobe/`); refeed of NZBs inside a post (`refeed_nzb`, off); early per-file publish (`daemon/earlyfile.rs`, off, and blocked while any rename pass is on); built-in indexer + Newznab facade, Spotnet, predb (feature `indexer`, opt-in via `index_groups`/interests); watchlist, Plex list sources, RSS (`nzbfast-meta`); poster wall; scheduler, quotas, speed limits; queue-finished action (`none|script|sleep|shutdown`).

---

## 4. Integrations (full lists)

**Usenet**

| Item | Detail |
|---|---|
| NNTP | Own client (`crates/nzbkit-base/src/nntp.rs`), TLS on 563 by default via rustls, `tls_hostname`, `NZBFAST_EXTRA_CA`, optional kTLS; no certificate-verification bypass found. SOCKS5 and `bind_ip` per server. |
| Server tiers | `level`, `group`, `retention_days`, `block_bytes`, `block_account`, `connections` (default 100, auto-trimmed), `pin_connections`, warm pool (`crates/nzbkit-base/src/config.rs:76-190`). |
| Spotnet | Signature-verified spots (`crates/nzbkit/src/spot.rs`), indexer feature. |
| predb | IRC `irc.synirc.net` (off), historical seed from api.predb.net (`daemon/predb_seed.rs`). |

**Indexers / sources (all opt-in)**

| Kind | Source |
|---|---|
| External Newznab accounts (incl. Prowlarr, Hydra) and nzbindex.com | `crates/nzbfast-meta/src/newznab.rs`, `nzbindex.rs`; `indexers` setting |
| RSS feeds (NZBGet-style rules) | `crates/nzbfast-meta/src/rss.rs`; `feeds` |
| Watchlist, Plex watchlist RSS / linked account | `daemon/watchlist.rs`, `crates/nzbfast-meta/src/listsrc.rs`, `plex.rs` |
| X-DNZB headers on `addurl` (`X-DNZB-Failure`, `-FailureLink`, `-Category`) | `daemon/fetch.rs:51,175,396` |

**Notification targets** (`core/notify.rs:47-81`): `kodi`, `plex`, `jellyfin` (also Emby), `webhook`, `discord`, `slack`, `telegram`, `pushover`, `ntfy`, `gotify`, `apprise` (API server), `email` (native SMTP). Lifecycle events (§5) go to `webhook` targets only.

**Metadata / identity** (network)

| Service | Default | Use |
|---|---|---|
| `api.srrdb.com` | **on** (`identity_lookup=true`, `serve/startup.rs:1242`) | Archive-CRC → release name + IMDb, once per completed job with an inner CRC (`daemon/naming.rs:134-180`, `core/srrdb.rs`) |
| `api.xrel.to` | on with indexer + identity_lookup | P2P name → IMDb (`core/xrel.rs`) |
| TVmaze, Wikidata/QLever, Wikipedia, AniList, MusicBrainz, CoverArtArchive, OpenLibrary, IMDb datasets, iTunes, TMDB/OMDb (keyed), release calendars | only with the indexer enabled | Wall enrichment (`tasks/tasks/enrich.rs`, `crates/nzbfast-meta/src/wall.rs`) |

**\*arr apps:** as a SAB/NZBGet download client for Sonarr, Radarr, Lidarr, Readarr, Whisparr (categories `* tv movies music books`; the code documents that Whisparr v3 and Readarr fail the category test out of the box, `daemon/daemon_cats.rs:89-111`), and as a Newznab indexer. Outbound *arr calls exist only in the give-up breaker, Sonarr/Radarr v3 only (§9).

**Other outbound:** GitHub Releases `latest.json` + `.sig` (update check, on by default, 90 s after start then every 6 h; `daemon/update.rs:33-34`, `tasks/tasks.rs:1808-1850`); indexer FailureLink URLs (`failure_link`, off); user scripts.

---

## 5. External APIs / interfaces

**Router** (`serve/http.rs:1400-1826`): one `tiny_http` listener, trailing slash normalised.

| Path | Auth | Purpose |
|---|---|---|
| `/api` (GET/POST) | key / session (below) | SAB-compatible and native modes (`handle_api`, `http.rs:995`) |
| `/jsonrpc`, `/jsonrpc/<m>`, `/<user>:<pass>/jsonrpc` | HTTP Basic, password = a key | NZBGet JSON-RPC 1.1 (`api/sabcompat.rs:2705-2980`) |
| `/newznab/api`, `/api?t=…`, `/getnzb/<id>` | apikey or nzbkey | Newznab facade over the local index (indexer feature) |
| `/jobnzb/<nzo_id>` | full key or session | The job's spooled .nzb |
| `/stream[/<id>]` | **byte-serving unauthenticated**; library trigger needs key or `?t=` | Play while downloading, 64-thread cap (`http.rs:94-150`) |
| `/m3u/<id>`, `/preview/probe/<id>`, `/preview/media/<id>` | full key, session or `?t=` job token | Playlist, container probe, fMP4 remux |
| `/watch?url=&name=` | full key | Fetch + enqueue at Force, 303 to `/m3u` |
| `/metrics` | full key or session, or `metrics_open` | Prometheus |
| `/login`, `/logout`, `/handoff`, `/`, `/wall`, `/manual`, `/i18n/*`, `/config/categories` | session / none | Dashboard; `/config/categories` 302s for the *arr "category missing" link |

**Auth** (`serve/http.rs:1098-1310`, `daemon/httputil.rs`, `daemon/bootstrap.rs`):
- Key from `?apikey=` > `X-Api-Key` / `Authorization: Bearer` header > form field; constant-time compare. Keys: 48 hex chars minted on a genuinely new install and stored 0600 in `<cfgdir>/apikey` (`bootstrap.rs:449-453, 616-720`).
- **`nzbkey`** (add-only tier): `addfile`, `addurl`, `version`, `status`, `fullstatus`, `get_cats` (`http.rs:1185-1188`); `complete_dir` and password-warning names withheld. On JSON-RPC: `append`, `version`, `status`. The manual says only addfile/addurl (drift). Bootstrap hatch: with no apikey but an nzbkey, only `mode=config&name=apikey` is allowed, and the body cannot swap the name (`api/api/config.rs:585-600`).
- `mode=version` with no key is allowed (healthcheck); open mode only when neither key is set or `NZBFAST_OPEN=1`.
- Refusal: HTTP 403 with SAB's exact phrases `API Key Required` / `API Key Incorrect`. Bad-credential ladder: 10 failures/60 s per transport IP → 429, but it **only labels** refusals and never refuses a correct key (`httputil.rs:10-60`).
- Dashboard login (optional): Argon2id, cookie `nzbfast_session_<port>` + `X-CSRF-Token`, 14-day sliding TTL (`daemon/websession.rs`). `same_site_only` rejects cross-site browser requests; curl/Go clients pass.
- CORS via `cors_origin` (default none). No URL-base/sub-path support; `public_base` builds links from `X-Forwarded-Host/Proto`.

**Error convention:** mode handlers answer HTTP 200 with `{"status":false,"error":"<English sentence>"}`, sometimes with a `reason` token; unknown mode → `unimplemented mode X`. `output=xml` is honoured on every mode.

**Job modes (SAB-shaped, with additive nzbfast keys):**

| Mode | Notes |
|---|---|
| `addfile` | multipart only; `nzbname`, `cat` (`*` = none), `priority` (−100 default, −2 paused … 2 force, or words), `pp`, `script`, `password`, `stream=1`. Reply `{"status":true,"nzo_ids":[id],"held":[…]}` (`api/api/queue.rs:1288-1378`). |
| `addurl` | `name`=URL; the daemon fetches synchronously in the HTTP worker; fetch failure is an error reply, not a queued job. |
| `addnzblnk` | `nzblnk:` via local index then indexers; full key; honours `dupe_ok`. |
| `queue` | filters `cat`, `nzo_ids` (bypasses paging), `start`, `limit`, `search`. Slot extras: `origin`, `activity`, `unpack{}`, `repair{}`, `health{}`, `media`, `archive_shape`, `duplicate_key`, `held_for`, `alt_offer`, `pause_cost`, `insurance`, `space_short`, … Top-level `version` = `"4.5.0"` (`daemon/sabvocab.rs:26`). |
| `queue&name=delete\|purge\|pause\|resume\|switch\|priority\|rename\|promote_file\|undelete` | `delete` returns an undo token (600 s window, `daemon/cancelundo.rs:94`); `del_files=1` goes to Trash by default on macOS/Windows. |
| `history` | filters `failed_only`, `status`, `cat`, `nzo_ids`, `search`, `bucket=done\|failed\|locked`, `start`, `limit` (default 500, `history.rs:449`). Keys: SAB set (`storage`, `path`, `fail_message`, `bytes`, `completed`, …) plus `origin`, `fail_kind`, `fail_hint`, `fail_action`, `retries`, `auto_retry_at`, `auto_retry_why`, `disk_full`, `space_needed`, `password_required`, `unpack_blocked_by`, `move_pending`, `move_failed`, `moved_to`, `filed_as`, `identity_*`, `media`, `archive_shape`, `cleaned_*` (`history.rs:1230-1375`). `last_history_update` = revision counter. |
| `history&name=delete` | `value=ids\|all\|failed\|completed`, `del_files=1`; undo token. |
| `retry` | history → queue, same `nzo_id`; `retry_move` for a failed move. |
| `change_cat`, `set_password`, `pause`/`resume` (global), `offline`/`online` | `set_password` on a `password_required` history job triggers a background unlock. `resume` never undoes `offline`. |
| `get_files&value=<id>` | Lists the **NZB's declared input files** (including par2), not extracted outputs; rows `nzf_id`, `filename`, `bytes`, `status`, `state` (`queued\|active\|deferred\|damaged\|complete\|published\|recovery`). Answers only **queue rows** (active table, tail table, or parsed spool); a history row returns `{"status":false,"files":[],"error":"unknown nzo_id"}` (`api/api/queue/files.rs:44-140, 310-325`). |
| `nzb_preview` | POST NZB, no enqueue; `{checked, health{bucket, completable, per_server, …}}`. |
| `dashboard` | Revisioned poll: `queue_rev`, `history_rev`, `events=<seq>` → `queue\|null`, `history\|null`, `events[]`, `events_seq`, `events_reset` (`api/api/queue.rs:885-982`). Documented as dashboard-only. |
| `playback`, `stream_token` | The only frozen wire contract ("contract v1": keys may be added, never renamed; `packaging/android/compose-app/CONTRACT.md`, `api/api/playback.rs:1-19`). |

**Config modes** (full key): `get_config` (SAB envelope + `nzbfast{}` block of ~190 settings rows, credentials masked as `has_*`; `api/api/config.rs:242-533`); `config&name=<k>&value=<v>` — **one setting per call**, GET params or POST JSON `{"name","value"}`, validated by `apply_setting`, reply `{"status":true,"live":bool,"saved":bool,"warning":…}` (`config.rs:556-717`); `get_cats`, `get_scripts`; `apikey_show`, `apikey_new`/`nzbkey_new` (POST + same-site); `backup_export` (**unmasked** API key and obfuscated provider passwords) / `backup_import`; `import_probe` / `import_apply` (SAB/NZBGet); server modes incl. `server_secret` (returns **deobfuscated provider credentials**).

**System modes:** `version` (`{"version":"4.5.0","nzbfast":"1.7.1","beta":…,"hs_proof"?}`), `status`/`fullstatus`, `warnings`, `log`, `report`, `usage`, `stats`, `fs_list`/`fs_mkdir`, `remote_info`, `restart` (**no-op**, SAB compat), `restart_daemon`, `shutdown` (POST), `update_check`, `notify_test`.

**NZBGet JSON-RPC:** `version` ("21.0"), `status`, `listgroups`, `history`, `append` (base64 content or URL; `PPParameters` stored and echoed **only on the base64 path**, `sabcompat.rs:2110-2210`), `editqueue` (Group*/History* actions; `HistoryDelete` hides rather than deletes so dupe identity survives), `config` (reports `KeepHistory=7`), pause/resume/rate/log; stubs for the rest.

**Push channels (no WS/SSE/long-poll):**
- **Event ring**: 512 in-memory events, `seq` per boot, `schema_version` 1 (`daemon/histstore.rs:1122-1175`). Kinds: `job.added|started|finishing|repaired|completed|failed|retried|requeued|switched|replaced|delete_kept`, `queue.idle|paused|resumed|finished_action`, `watch.picked`, `nzb.refeed`, `watchlist.upgraded`, `giveup.tripped`, `disk.low`, `quota.reached`, `storage.slow`, `server.block_low|block_spent`, `update.available`.
- `job.completed` payload: `{nzo_id, name, category, locked, moved_to, bytes, repaired, archive_shape}`; `moved_to` is empty unless `out_dir` lies outside the output root, so **the event carries no path in the common case** and no `unpack_blocked_by` (`histstore.rs:1267-1289`).
- **Signed webhooks** (`daemon/hooks.rs`): `notify_targets` entries of kind `webhook` with `events` (dotted kinds or `job.*`). Body = ring event + `delivery: "<boot_ms>-<seq>"`; headers `X-NzbFast-Event`, `X-NzbFast-Delivery`, optional `X-NzbFast-Signature: sha256=<HMAC>`. 2xx delivered; any other HTTP status is terminal; transport errors retry after 10 s, 60 s, 5 min then drop; per-target FIFO lane with a 512 backlog that **drops the oldest** on overflow (`hooks.rs:423, 607-614`); a 256-slot router channel that drops on full. The manual calls this "at-least-once"; in practice it is best-effort with gap detection by `seq`.

**Scripts:** post-processing script (SAB argv/`SAB_*` env and NZBGet `NZBPP_*` env; chain; exit codes never change job status; 3600 s timeout; sandboxed by default, `daemon/script.rs`, `nzbget_script.rs`); pre-queue script (`prequeue.rs`, 30 s, env includes `NZBFAST_NZO_ID`, `NZBFAST_ORIGIN`); queue-finished script.

**Prometheus** `/metrics` (`api/metrics.rs`): `nzbfast_build_info`, `uptime_seconds`, `download_rate_bytes_per_second`, `queue_jobs{state}`, `queue_bytes_*`, `history_jobs`, per-server connections/latency/missing/reconnects, memory budget and RSS. No per-job metrics.

**Versioning:** no OpenAPI, no API version field, no stability statement for native modes (`docs/MANUAL.html:1688-1702` is a one-table summary). Settings names are called stable ("renaming one is a settings.json migration", `daemon/settings.rs:113-114`). The SAB version `4.5.0` is spoofed "because the *arrs feature-gate on it" (`sabvocab.rs:24-26`).

---

## 6. Background jobs / commands

There is no command queue; work runs on tokio tasks, dedicated threads and lanes.

| Job | Cadence | Where |
|---|---|---|
| Download runner (pick, guards, one active job) | continuous | `tasks/tasks/runner.rs`, `tasks/tasks/worker.rs` |
| Post-processing lane | per finished fetch, width `postproc_jobs` (2); heavy-CPU permit serialises repair/unpack | `daemon/postproc.rs`, `core/lanegate.rs` |
| Mover | per owed move, one lane per destination device | `daemon/mover.rs` |
| Auto-retry | `auto_retry_at` due (default +20 min, transport +2 min) | `daemon/daemon_retry.rs` |
| Stall watchdog / slow-job demotion | continuous | `tasks/tasks/stall.rs` |
| Post-health prober | queued jobs | `tasks/tasks/health.rs` |
| Connection tuner / idle ladder | idle | `tasks/tasks/tuner.rs` |
| Prefetch sidecar, spill | idle servers | `tasks/tasks/sidecar.rs`, `spill.rs` |
| Watch folder | fs notify + poll | `tasks/tasks/watchfolder.rs` |
| History retention sweep | 1 min | `daemon/histstore.rs:1446` |
| Webhook lanes | per event; lanes exit after 60 s idle | `daemon/hooks.rs` |
| Update check | 90 s after boot, then 6 h | `daemon/update.rs`, `tasks/tasks.rs:1808-1850` |
| Scheduler (pause/speed/server enable/quota reset) | weekly minute-of-week, **local time** | `daemon/sched.rs` |
| Early-file publish poll | 1 s (only if enabled) | `daemon/earlyfile.rs:150` |
| Heal auto sweep | weekly (off) | `daemon/healauto.rs` |
| Library recheck | `library_recheck_secs` (21600) | `daemon/stream.rs` |
| Indexer scan, enrichment, IMDb ratings, predb, watchlist, RSS, list sync | per setting (indexer feature / opt-in) | `crates/nzbfast-meta/`, `tasks/tasks/enrich.rs`, `tasks/tasks/expected.rs` |
| Spool maintenance (orphans, retired snapshots) | startup / periodic | `daemon/maint.rs` |

---

## 7. Configuration surface

**Files** (`daemon/bootstrap.rs:43-140`):

| File | Content |
|---|---|
| `config.json` (CLI default `config.local.json` in cwd; Docker `/config/config.json`) | Server list |
| `settings.json` (sibling) | Flat map of keys changed in the UI; **overrides matching CLI flags at launch** (`bootstrap.rs:43-47`) |
| `apikey` (sibling) | Minted key, 0600 |
| `.spool/` (sibling) | `queue.jsonl`, `history.jsonl`, NZB copies, usage/quota ledgers, `undo/`, art cache, `serve.lock` |
| `index.db` | Indexer only; default relative path, so the cwd matters |
| `runtime.json` | `{pid, port, tls, token, version}` for launcher handshakes |

If the config file is absent, a SABnzbd install's server list found on the machine is adopted automatically, even when the path was named explicitly (`crates/nzbkit-base/src/config.rs:980-1000, 1161`).

**CLI** (`crates/nzbfast/src/lib.rs`): global `--config`, `--mem-limit`; `serve` flags `--port 6789`, `--bind 0.0.0.0`, `--tls-cert/--tls-key`, `--open`, `--apikey`, `--nzbkey`, `--out`, `--watch`, `--script`, `--min-free`, `--quota`, `--connections`, `--speedlimit`, `--schedule`, `--library-cats`, `--index-*`. Many other subcommands (`get`, `verify`, `extract`, `import-sab`, `setup`, `stream`, benchmarks).

**Environment:** `docs/ENVIRONMENT.md` documents 296 rows (49 Supported, 23 Experimental, 223 Debug-only). Operator-relevant: `NZBFAST_CONFIG`, `NZBFAST_OPEN`, `NZBFAST_PORT_LOCKED`, `NZBFAST_LOG`/`RUST_LOG`, `NZBFAST_EXTRA_CA`, `NZBFAST_AUTO_RETRY_SECS`, `NZBFAST_NO_ENRICH` (disables all metadata/identity calls). `NZBFAST_APIKEY`, `NZBFAST_PORT`, `NZBFAST_OUT`, `NZBFAST_WATCH`, `PUID`, `PGID` are read only by the container entrypoint (`packaging/docker-entrypoint.sh`) and are not in ENVIRONMENT.md.

**Runtime settings** (`daemon/settings.rs`, ~190 rows in groups PATHS, DOWNLOAD, SPEED, RENAME, INDEXING, AUTOMATION, INTERFACE, KEYS, RUNTIME). Read with `get_config`, write with `config`. Live by default; restart-only: `port`, `bind`, `tls_cert`, `tls_key`, `index_db`, `mem_limit` (reported in `nzbfast.pending`). Defaults relevant to a client:

| Setting | Default | Source |
|---|---|---|
| `auto_rename` | **true** | `serve/startup.rs:1243` |
| `rename_junk` | **true** | `daemon/daemon.rs:3003` |
| `rename_media_only`, `rename_from_nzb`, `episode_titles` | false | `daemon/daemon.rs:2998-3005` |
| `identity_lookup` | **true** (srrdb) | `serve/startup.rs:1242` |
| `par_cleanup` | true | `serve/startup.rs:1216` |
| `write_manifest` | true | `serve/startup.rs:1083` |
| `dupe_action` / `dupe_scope` | `pause` / `smart` | `serve/startup.rs:1370-1371` |
| `auto_retry_mins` | 20 | `crates/nzbfast/src/lib.rs:1504` |
| `post_health` / `post_health_defer` / `post_health_fail` | true / true / false | `serve/startup.rs:1145-1149` |
| `alt_hold_count` / `alt_auto_switch` / `alt_auto_search` | 2 / **true** / false | `daemon/altcand.rs:136-142` |
| `arr_giveup_threshold` | 0 (off) | `serve/startup.rs:1461` |
| `move_completed`, `move_completed_cats`, `write_through` | empty / empty / false | `serve/startup.rs:1100` |
| `early_file_publish` | false | `serve/startup.rs:1079` |
| `refeed_nzb` | false | `serve/startup.rs:1380` |
| `update_checks` | true | `serve/startup.rs:1182` |
| `script_confined` | true | `serve/startup.rs:1381` |
| `script_timeout_secs` | 3600 | `serve/startup.rs:1410` |
| `min_free` | 2 GB | `daemon/watchlist.rs:106` |
| `postproc_jobs` | 2 | `serve/startup.rs:1217` |
| `history_keep_count` / `history_keep_secs` | 0 / 0 (unlimited) | `serve/startup.rs:1065-1066` |
| `password_prompt` | `done` | `serve/startup.rs:1230` |
| `queue_finished_action` | `none` | `daemon/finish_action.rs` |

Structured settings (`cat_meta`, `smart_folders`, `notify_targets`, `arr_instances`, `indexers`, `feeds`, `watchlist`, `schedule`, `custom_categories`) take JSON strings. `custom_categories` are release-classification kinds for the indexer/wall and renaming, not download folders (`docs/DESIGN-user-categories.md`).

---

## 8. Platform / infrastructure concerns

- **OS and packaging** (`packaging/README.md:118-135`): macOS universal binary, DMG, SwiftUI wrapper (`macapp/`), launchd agent, Homebrew; Windows x64 (+ ARM64 beta) Inno installer, **unsigned**, per-user `nzbtray` launcher, **no Windows service mode**; Linux tarballs (glibc/musl, x86_64/arm64/armv7), hardened systemd unit, `.deb`/`.rpm`/flatpak beta; Synology `.spk`, QNAP `.qpkg` (beta), FreeBSD rc.d ("untested on real hardware"), Unraid/TrueNAS/CasaOS/Umbrel catalogue entries; Android (experimental, slim build as child process) and iOS (experimental, FFI, simulator only).
- **Container** (`Dockerfile`): `rust:1-bookworm` → `debian:bookworm-slim`, digest-pinned; runtime `unrar` (non-free fallback), tini, gosu, curl; volumes `/config`, `/downloads`, `/watch`; port 6789; healthcheck is keyless `mode=version`. Images `nzbfast/nzbfast` and `ghcr.io/nzbfast/nzbfast`, amd64+arm64. The entrypoint refuses to start with an empty/unreadable key file or an install that ran before without a key. The sample compose adds `cap_drop: ALL` and an optional Watchtower sidecar that mounts `docker.sock`.
- **Single process, single node.** `serve.lock` enforces one daemon per spool; on filesystems that cannot lock it is **silently skipped** (`serve/startup.rs:407-470`). No clustering, replication or shared-state mode. Multiple instances need separate config dirs and ports; `nzo_id` is only unique per install.
- **Filesystem:**
  - No incomplete folder: files are preallocated and written at `<out_root>/<cat>/<stem>/` from the first article, so their presence means nothing about completion.
  - `storage` is `out_dir` verbatim; there is no remote-path mapping. The docs require identical mount paths in both containers (`docker-compose.yml:95-130`, `README.md:118-131`).
  - Dotfiles in job dirs: `.nzbfast.journal` (removed at finalize), `.nzbfast.manifest` (kept), plus transient `*.nzbfast-partial`, `.nzbfast-trash`, `.nzbfast-replaced-<pid>`, `.nzbfast-holds.*`, `.nzbfast-repair-slab.*`.
  - The systemd unit sets `UMask=0077` (`packaging/systemd/nzbfast.service:54`); `out_umask` must be set for an importer running as another user.
  - Disk need is 1× only for one-pass shapes; there is no per-job reservation (§3).
- **Resources:** one memory budget, ¼ RAM clamped to 256 MiB–16 GiB (≤ ½ cgroup limit in containers), spilling to disk (`crates/nzbkit-base/src/mem.rs`); SIMD yEnc and parallel PAR2; 504 `unsafe` sites, concentrated in SIMD/GF16/memops and the Win32 tray.
- **Security posture:**
  - The API key is effectively root. It can read provider passwords (`server_secret`), export backups with the key, edit scripts and shut down the process.
  - Plain HTTP by default; native TLS is opt-in and restart-bound.
  - Legacy keyless installs on `0.0.0.0` are still honoured by native launchers (`bootstrap.rs:672-693`).
  - `/stream` byte-serving is unauthenticated by design.
  - The SSRF guard allows loopback and RFC1918 (`core/netfetch.rs:1-45`).
  - Scripts and external tools run under sandbox-exec or bwrap.
  - `queue_finished_action` can put the host to sleep or shut it down.
- **Updates:** notify-only, ed25519-signed `latest.json` with an anti-rollback serial (`docs/UPDATE-DESIGN.md`, `daemon/update.rs`). No self-update. Only the latest release gets security fixes (`SECURITY.md:37-40`). No API or semver compatibility policy.
- **Project health:**
  - History: 63 public commits, all "public snapshot (from private …)" by `nzbfast <releases@nzbfast.com>`, 2026-07-27 → 2026-09-26. Real development happens in a private tree (`CONTRIBUTING.md:88-100`).
  - Releases: 32 nzbfast tags, v1.0.10 → v1.7.1, with a minor version roughly weekly, plus 13 parfast tags.
  - Maintainer: pseudonymous, and says it builds "with heavy use of AI coding assistants (mostly Claude)" (`CONTRIBUTING.md:102-116`).
  - CI: 21 workflows (nextest, clippy `-D warnings`, CodeQL, Scorecard, fuzz smoke over 21 cargo-fuzz targets, SLSA provenance for tarballs, size gate).
  - Comments are very long and cite about 268 private `research/*.md` files that are not in the public tree.

---

## 9. Interactions with other *arr apps

**As SABnzbd for the *arrs** (`docs/MANUAL.html` §11; `api/sabcompat.rs`):
- The *arr adds via `addfile` with `nzbname` (or `addurl`), polls `mode=queue`/`mode=history`, and imports when history reads `Completed` from `storage`. The facade is tuned for this:
  - `Moving` is shown while a move is owed.
  - Scripts are awaited before park so the *arr never imports before a script has moved files (`daemon/hooks.rs:143-200`).
  - `retry` keeps the `nzo_id`.
  - `resume` does not undo offline.
  - `restart` is a no-op.
  - `KeepHistory=7` is reported on JSON-RPC.
  - `HistoryDelete` only hides the row.
  - "Needs a password" is surfaced as a SAB warning, because "a password prompt is invisible to an *arr" (`sabcompat.rs:37-170`).
- **Origin detection:** `origin_of` returns `arr` when `nzbname` is present or the mode is `addurl`, else `dashboard` (`daemon/origin.rs:32-37`). `api_origin` overrides this with `arr:<token>` for **any** User-Agent whose first token (before `/` or space, lowercased, `[a-z0-9-]`, ≤ 24 chars) is not `mozilla` (`origin.rs:147-176`). Go's default `Go-http-client/1.1` therefore becomes `arr:go-http-client`. `is_arr_origin` accepts both spellings (`origin.rs:46-48`).
- **What *arr origin changes:**

  | Behaviour | *arr origin | Other origins |
  |---|---|---|
  | Storage-deleted flip (Completed → Failed when the folder vanishes) | skipped | applied |
  | Automatic hunt, manual `alt_hunt`/`alt_hunt_pick` | refused ("the *arr owns the retry") | allowed if configured |
  | `alt_offer.search` | false | true |
  | Give-up breaker counting | eligible | watchlist only |
  | Auto-retry, dupe hold, renaming, junk sweep | **unchanged** | — |

- **Outbound *arr calls** (only in `daemon/giveup.rs:509-710`, Sonarr/Radarr v3, `X-Api-Key`):
  - Preconditions: `arr_giveup_threshold` > 0 and a matching entry in `arr_instances`.
  - Ownership check: `GET /api/v3/history?downloadId=<nzo_id>`.
  - Lookup: `GET /api/v3/queue?pageSize=1000`, with `/api/v3/parse?title=` as fallback.
  - Unmonitor: Sonarr `PUT /api/v3/episode/monitor`; Radarr `PUT /api/v3/movie/{id}` with `monitored:false`.
  - Remove: `DELETE /api/v3/queue/{id}?removeFromClient=false&blocklist=true&skipRedownload=true`.
  - Not documented in the manual.
- **As a Newznab indexer:** `/newznab/api` serves the local header index (tv/movie searches only; music/book empty), with `/getnzb` links that embed the caller's key.
- **Overlap with *arr roles:** indexer + Newznab (Prowlarr), watchlist/list sources/RSS (Sonarr/Radarr monitoring, import lists), renaming and filing (import/rename), hunt/spares/FailureLink regrab/give-up (failed-download handling), poster wall (library browsing, Overseerr), notifications (Connect), streaming (media server).

---

## 10. Outdated / legacy candidates

| Item | Evidence | Note |
|---|---|---|
| Legacy `queue.json` | `daemon/queuestore.rs:1-40` | One-way migration to `queue.jsonl`; comments still say `queue.json` (`origin.rs:54,67`). |
| Spoofed SAB `4.5.0`, NZBGet `21.0` | `daemon/sabvocab.rs:24-26`; `sabcompat.rs` | Compatibility shims; client feature gates depend on them. |
| No-op `mode=restart`, `delete_nzf` always refused, `mark_as_completed` refused, JSON-RPC stubs | `api/api/system.rs:1247-1252`; `sabcompat.rs` | SAB/NZBGet parity stubs. |
| Keyless legacy installs honoured | `daemon/bootstrap.rs:672-693` | Fail-open for pre-key installs on native launchers. |
| Obfuscated (not encrypted) provider passwords | `crates/nzbkit-base/src/config.rs:855-990` | Cleartext also accepted on read. |
| Automatic `sabnzbd.ini` adoption | `crates/nzbkit-base/src/config.rs:980-1000` | Surprising on a box that also runs SAB. |
| Docs drift | `docs/ARCHITECTURE.md` places daemon files in `crates/nzbfast/src/serve/`; `splitjoin.rs` and `healauto.rs` paths; INTEGRITY line refs; MANUAL lists non-existent modes (`wall`, `watchlist`, `feeds`, `smart_folders`, `schedule`); `job.rs:2938` says "no SIGTERM handler" but `daemon/daemon_shutdown.rs:479-497` installs one; `http.rs:163` "either key" is stale; `settings.rs:506-509` implies alt defaults hold nothing while `alt_hold_count`=2 and `alt_auto_switch`=on; MANUAL says webhooks are "at-least-once". | Code split in Sept 2026 left docs behind. |
| English-prefix failure classification | `core/failkind.rs:426-444` | Typed codes only for transport; a message rewording changes `fail_kind`. |
| SAB labels ENCRYPTED/INCOMPLETE/PROPAGATING not emitted | `api/sabcompat.rs:847-851` | Partial SAB parity. |
| `unrar` binary in the image | `Dockerfile:57-75` | Fallback only since the `rars` crate. |
| 223 Debug-only env kill-switches, 23 Experimental knobs | `docs/ENVIRONMENT.md` | Rollout-by-flag development; may vanish between releases. |

---

## 11. Integration notes for bonnyread

bonnyread plans NZBFast as its only Usenet client, driven through the SABnzbd adapter (`nzbname = <Download UUID>` marker, `docs/spec/05-downloads.md:129`; completion rule DLD-036). The facts below affect that adapter.

**Completion rule (the only safe point to import).** Read the history row by `nzo_ids=` and import from `storage` only when **all** hold:
1. SAB `status == "Completed"` (not `Moving`; queue-side `Moving`/`Verifying`/`Repairing`/`Extracting` are still busy). This implies `move_pending=false` and not storage-deleted.
2. `password_required == false`. A locked job is `Completed` with the archive still packed (`daemon/job.rs:1640-1652`), and in `password_prompt=never` mode `fail_message` is empty, so do not key on the message.
3. `unpack_blocked_by == ""`. It is also set when the `finalizing` write failed and post-processing was skipped (`job.rs:1545-1553`).
4. Not while `auto_retry_at` is non-null on a `Failed` row. That row will come back under the same `nzo_id` (§3).

Folder presence proves nothing (no incomplete dir). `job.completed` events and webhooks are hints only: they fire at park, before any move, and carry neither the path nor `unpack_blocked_by`. **(inference)** After the predicate holds, nzbfast does not touch the directory again except on explicit delete/recategorise/unlock/heal, or a `Payload` replace by a later add of the same stem. Hardlink or rename is safe from then on.

**Classify failures** with `fail_kind`, `fail_hint`, `fail_action`, `disk_full` and `retries` instead of parsing `fail_message`. These tokens come from an English-prefix classifier, so pin them with recorded-response tests (DLD-005). `interrupted by a restart` is `Local` and the files are left on disk; they need to be cleaned up or retried.

**Settings to force at adapter start-up** (one `mode=config` call each, then verify with `get_config`, since `settings.json` edits made in the UI override CLI flags):

| Setting | Value | Why |
|---|---|---|
| `auto_rename` | false | Otherwise film folders are moved/renamed and TV files renamed before import. |
| `rename_junk` | false | Otherwise nfo/sfv/samples are deleted in Movie/Tv jobs. |
| `rename_media_only`, `rename_from_nzb` | false; no `cat_meta.nzb_name` | Same. |
| `smart_folders` | empty | Rules override bonnyread's `cat` and can enable TV season filing. |
| `identity_lookup` | false | Stops the srrdb call per completed job (bonnyread owns naming). |
| `move_completed`, `move_completed_cats`, `write_through` | empty / empty / false | Keeps `Completed` a single-step signal and `storage` stable. |
| `dupe_scope` | `exact` | UUID `nzbname`s almost never produce a smart key (only a 4-digit `19xx`/`20xx` hex group gives one, and its head is unique), but `exact` removes the doubt. The same-post arm still holds a second queued copy of one post. |
| `dupe_action` | `fail` (inference: preferred over `pause`) | A held duplicate sits paused at −3 and is flagged only in `held`. `fail` gives a Failed row the adapter can classify. There is no "off". |
| `auto_retry_mins` | 0 if bonnyread owns retries; otherwise keep it and honour `auto_retry_at` | Auto-retry ignores origin. |
| `arr_giveup_threshold`, `arr_instances` | 0, empty | Never register bonnyread; it would receive Sonarr v3 calls. |
| `alt_auto_search`, `failure_link`, `refeed_nzb`, `insurance_cap_gb`, `heal_auto` | off / `off` / false / 0 / off | No second automation brain, no unexpected child jobs. |
| watchlist, `feeds`, `list_sources`, `indexers`, `index_groups` | empty | Competing grab engines. |
| `queue_finished_action` | `none` | Could sleep or shut down the host mid-import. |
| `update_checks` | false (optional) | bonnyread can surface updates. Removes the GitHub call every 6 h. |
| `out_umask` | e.g. `002` | The systemd unit's `UMask=0077` makes files unreadable to another user. |
| `history_keep_*` | leave 0; bonnyread deletes rows after import | With UUID names, rows never feed the dupe check. |

Leave `par_cleanup` and `write_manifest` on. The importer must ignore `.nzbfast.*` files and `*.nzbfast-partial`.

**Identity and correlation.**
- `nzo_id` is daemon-minted and stable across retry and restart. Store it as `client_ref` from the `addfile` reply, and match on it exactly because ids are prefix-ambiguous.
- There is no idempotency key. A retried `addfile` after a lost response creates a second job. The adapter must first look for its UUID in `queue`/`history` (by `nzbname`/`filename`) before re-submitting.
- bonnyread's Go client is tagged `arr:<token>` by its User-Agent, and `nzbname` alone would give `arr` anyway. That is desirable: no self-hunt, and no storage-deleted flip after bonnyread moves files away.
- Set an explicit User-Agent such as `bonnyread/<ver>` so NZBFast logs and the drawer name the client.

**Event channel.** Poll per DLD-035 via `mode=queue`/`mode=history` with `nzo_ids` (`last_history_update` is a cheap change counter). Optionally treat `mode=dashboard&events=` or a signed webhook (`X-NzbFast-Signature`, `delivery` for dedup) as a push hint. The ring is 512 entries, in memory, and per boot, and webhooks drop on overflow or after three transport retries. Re-sync from queue/history on `events_reset` or a changed boot prefix.

**Useful extras (optional).**
- `nzb_preview` gives a pre-grab availability verdict (one at a time, ≤ 25 s).
- `media` on rows gives codec/resolution facts measured from the bytes.
- `health` and `pause_cost` on queue slots.
- `get_files` lists only a queued job's NZB inputs. No API lists extracted outputs, so walk `storage`.

**Risks.**
- **API stability.** There is no versioned or documented native API. The SAB shape is the de-facto contract, held by NZBFast's own *arr certification tests. Pin a minimum `nzbfast` version from `mode=version` (the `nzbfast` field, not `version`), run contract tests against recorded responses per release, and treat nzbfast-only keys as optional. At a minor release roughly every week, drift is likely.
- **Bus factor about 1** (inference). A pseudonymous maintainer, a private upstream tree, AI-assisted development, and security fixes for the latest release only. This was the argument for keeping the adapter SAB-generic. Proposed D21 instead commits to NZBFast only, with a native integration; the mitigations it relies on are a minimum-version pin, contract fixtures and upstream requests (see `docs/design/nzbfast-integration.md`).
- **SPOF in topology C.** The daemon is single-instance, and `serve.lock` is silently skipped on NFS. HA bonnyread nodes can share one NZBFast only as a single-replica StatefulSet with an RWO volume for `/config` and a shared media volume mounted at identical paths. Usenet stops while it is down, and grab leasing must stay in bonnyread (ARC-015).
- **Credentials.** The full API key reads provider passwords and can shut down the daemon. Store it as a secret. Use the `nzbkey` only where add-only is enough; bonnyread needs queue/history and delete, so it needs the full key.
- **Defaults drift.** A user editing settings in the NZBFast UI can silently turn renaming or moves back on. Re-assert the forced settings periodically, or check `get_config` before each grab batch, and raise a health issue on mismatch.
- **Disk.** No per-job reservation, and resumed or disk-ladder jobs need about 2×. Keep bonnyread's own free-space checks.
- **Licence.** Integration over HTTP is aggregation, so GPL-3.0 places no obligation on AGPL bonnyread. Linking `nzbfast-ffi` or the crates in-process would be legal (GPLv3/AGPLv3 §13) but impractical: a Rust toolchain and a whole embedded daemon.
