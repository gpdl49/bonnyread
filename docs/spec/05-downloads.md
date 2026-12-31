# 05. Downloads

This file specifies the download lifecycle, from an accepted grab to the hand-off of complete files to import, and what happens to the client payload afterwards. It covers the download-client abstraction and its adapters, the `Download` record and its two state machines (phase and retention), time-based queue policies, file-content checks, extraction, the external processing hold, the reaction to typed import rejections, failure handling, the blocklist and redownload, the seeding manager, orphan housekeeping, and the search queue that decides *when* to search. What to grab is in `04-evaluation.md`; how files are identified, placed and recorded is in `06-import.md`. Phases: **P1** (torrent and Usenet clients, blackhole, policies, extraction, processing hold, seeding, search queue), **P2** (music CUE split, additional adapters), **P3** (DDL in-process downloader, book/comic specifics).

## Concepts

| Term | Definition |
|---|---|
| Download | The durable record of one payload bonnyread sent to one download client. Created before the client is called. Alias: Sonarr's "tracked download". |
| DownloadTarget | One `(Item, SlotDefinition)` pair that a Download is expected to fill. A Download has one or more targets and, per D20, the targets may name **several slots**. Alias: evaluation's grab "target". |
| Download client | A configured external client (qBittorrent, NZBFast, …) or an in-process client (blackhole, DDL). Represented by an adapter implementing `Client` (DLD-017). |
| Marker | The identifier bonnyread attaches to, or computes for, a client item so that it can match the item back: info hash, NZBFast `nzbname`, blackhole file name, DDL job id. |
| Observation | The normalised latest state of a client item, produced by an adapter from a client listing (a **snapshot**). |
| Phase | What the download means for the library: `submitting`, `downloading`, `extracting`, `processing`, `importing`, `import_blocked`, `imported`, `failed`, `abandoned`. |
| Retention | What is happening to the payload in the client: `none`, `active`, `seeding`, `stopped`, `removed`, `vanished`. Orthogonal to phase. |
| Condition clock | A per-download counter of seconds for which a condition (no progress, metadata, slow, …) has held **while bonnyread could observe it**. |
| Policy | A `DownloadPolicy` row: a condition, a scope, a threshold and an action. |
| Staging root | A bonnyread-owned directory on the same filesystem as the library root folders that receives extraction output, DDL output and processing-hold working copies. |
| Processing hold | The `processing` phase: import waits for an external tool to mark files ready or failed through the API (D20). |
| Reason class | The download-level category of an import rejection code that selects the default action: `content_blocked`, `permanent`, `overridable`, `transient`, `needs_user`, `not_wanted`, `partial`. |
| Seeding manager | The single component that decides when a torrent payload is stopped or removed after it leaves `downloading`. |
| Seed obligation | The tracker's minimum seeding requirement captured at grab time from the indexer's seed policy. |
| Unlinked | A payload from which no current library file came (provenance mode), or with which no library file shares storage (hardlink mode). |
| SearchIntent | A durable request to search for one `(Item, SlotDefinition)` in a lane (`user`, `redownload`, `added`, `backlog`). |
| Lane | A class of SearchIntent with its own throttle. |

Entity names for the library (`Title`, `Item`, `SlotDefinition`, `TitleSlot`, `ItemSlot`, `MediaFile`, `RootFolder`) follow `02-domain-model.md`. "Slot" in this file means a `SlotDefinition` as configured on the item's `TitleSlot`.

## Requirements

### 1. Ownership and principles

**DLD-001** (MUST) The `Download` row is the source of truth for every download bonnyread starts. It **MUST** hold the immutable release snapshot, the targets, the indexer, privacy, seed obligation and the client reference. The client is an observed system: its listings update the latest observation and **MUST NOT** be used to re-derive a download's identity, targets or items. _Source: design/downloads.md §1.2 I1, §3.1._

**DLD-002** (MUST) All download state that affects behaviour (phase, retention, clocks, targets, attempt counters, blocklist, search ledger) **MUST** be persisted in the database and survive restarts and HA failover exactly. In-memory state **MAY** exist only as a performance cache (for example the qBittorrent `rid`). _Source: design/downloads.md I2, §3.13._

_Status._ Pack placement and refusal state survive restart, including exhausted retries becoming blocked and cancellation remaining with the queue. See `TestTVPackImportStartupRecovery` and `TestTVPackImportRefusalFails`. Exact replay of every policy clock and HA failover remain unverified.

**DLD-003** (MUST) Exactly one component decides when a client item bonnyread manages is removed from its client: the failure handler while the download is before `imported`/`failed`, and the seeding manager (DLD-095) afterwards. Other code paths **MUST NOT** remove a managed client item. _Source: design/downloads.md I3._

Implementation (DLD-003, DLD-009, DLD-014, DLD-030, DLD-119; [#477](https://github.com/gpdl49/bonnyread/pull/477)): the grab saves the identity of the chosen download client with the Download (`torrent_target` or `usenet_target`) and, for torrents, the seeding obligation. Every managed client change, including publishing to a blackhole, first compares the saved client with the configured one. A new password, NZBFast API key, category or seeding setting keeps the same client. A new address, a new Qui proxy key or new blackhole folders make it a different client.

- On a mismatch nothing is sent. The Download's history records `client_action_blocked` with `download_client_target_changed`. One-time actions end. Submission and observation jobs check again every minute and continue when the original client is back. Housekeeping resumes blocked cleanup and seeding.
- Work queued by an older version uses the client saved on the Download. An older NZBFast Download without a saved client gets one when it commits its add intent, or later from an exact, unambiguous marker match. Without that match its cleanup stays blocked.
- An uncertain add is still only observed, never sent again.

**DLD-004** (MUST) Every reason carried by a download (failure, block, attention, policy firing) **MUST** be a typed enum value with an optional free-text `detail` for display only. Components outside client adapters **MUST NOT** branch on text supplied by a client, tracker or indexer. _Source: design/downloads.md §3.1.4; D19; A10._

**DLD-005** (MUST) Where a client or tracker reports state only as text (tracker announce messages), the adapter **MUST** classify the text into an enum at the adapter boundary, and each such classifier **MUST** have per-client unit tests with recorded messages. The tracker-message classifier **MUST** be shared with the indexer layer (`03-acquisition.md`). _Source: A10; design/downloads.md §3.3._

**DLD-006** (MUST) Policy evaluation **MUST** be a pure function `evaluate(download, observation, policies, now) → []Action` with no I/O, so that it is table-testable and simulate mode (DLD-060) needs no interception layer. _Source: design/downloads.md §3.1.5._

**DLD-007** (MUST) A push notification from a client or script **MUST** only trigger an immediate poll of that client; it **MUST NOT** change download state by itself. _Source: design/downloads.md §3.1.6._

### 2. Grab hand-off and Download creation

**DLD-008** (MUST) When evaluation commits a grab (`04-evaluation.md`, grab reservation), the `Download` row with `phase=submitting`, `retention=none`, one `DownloadTarget` row per `(item, slot)` target, and a `download.submit` job **MUST** be inserted **in the same database transaction** as the grab reservation. The client **MUST NOT** be called inside that transaction. _Source: design/downloads.md §3.5; design/evaluation.md §3.16._

**DLD-009** (MUST) The grab hand-off **MUST** carry: the release snapshot (indexer id, GUID, title, size, protocol, info hash if known, indexer flags, parsed quality and custom-format digest), the payload reference (`TorrentFile | Magnet | NZB | LinkGroups`), the source (`rss | search | interactive | irc | backlog | redownload | user_push`), the target set, the grabbing user (if any), and client-routing hints (tags, per-indexer client override). _Source: design/downloads.md §3.4, §3.9.1; design/evaluation.md §3.3._

**DLD-010** (MUST) A single grab whose release was selected by several slots of the same item(s) **MUST** produce **one** Download with one target per `(item, slot)` pair. bonnyread **MUST NOT** send the same release to a client twice because several slots want it. _Source: D20 (amends D4); open-issues B1(a); design/evaluation.md §3.13._

**DLD-011** (MUST) For torrents, the seed obligation (minimum ratio, minimum seeding seconds, and pack seeding seconds when the release is a pack) **MUST** be captured into `Download.seed_obligation` at grab time from the indexer's seed policy returned with the fetched payload (`03-acquisition.md`). It **MUST NOT** be looked up again later. Seed policy and download-client routing are owned by the download lifecycle; the indexer supplies hints only. [OPN-006] _Source: design/downloads.md §3.4 notes; design/acquisition.md §3.11; open-issues C (Acquisition)._

_Status, DLD-011 (D45)._ A torrent pack records one client identity, privacy flag and seed obligation for the whole payload. The indexer's pack seed time is applied when reserving the grab. The info hash is saved when advertised or supplied by a magnet, or with the add intent when first available from the fetched metainfo. The same retention worker applies whole-torrent ratio or time and waits for all claims to settle. `TestTVAutomationE111` exercises the public pack and upgrade. `TestTVTorrentPackImportReplayAndRetention` exercises a private pack and a pending claim.

**DLD-012** (MUST) `Download.private` **MUST** be set from the indexer definition at grab and OR'd with the client's reported private flag when the adapter reports one (`Caps.ReportsPrivate`). Once true it **MUST NOT** revert to false. _Source: design/downloads.md §4.4 step 1._

_Status._ `TestTVAutograbTorrentCommit` and `TestTorrentSeedObligationCapturedAtGrab` check the stored torrent privacy and seeding snapshot. Client observations preserve a previously true private flag (`internal/domain/downloads/torrent_seeding.go`). TV season packs and multi-episode pack downloads currently accept Usenet only (`internal/kinds/tv/pack_grab.go`). Torrent packs and their seed obligations remain unimplemented.

**DLD-013** (MUST) The `download.submit` job **MUST**, in order:
1. fetch the payload through acquisition's `Fetch` (which takes a grab budget ticket);
2. persist the marker before calling the client. For torrents, persist the info hash from the `.torrent` or magnet as `marker` and `info_hash`. For NZBFast, use the Download UUID;
3. apply the grab-time file-content check (DLD-063);
4. select a client (DLD-023);
5. call `Client.Add` with the marker, category/labels and save path;
6. on unambiguous acknowledgement, record the client reference, advance to `downloading`, set `retention=active`, and request an immediate poll. Reconcile uncertain or duplicate results under DLD-014.
_Source: design/downloads.md §3.5, §4.1 step 1._

**DLD-014** (MUST) Persist submission intent and the exact marker before calling the client. A submit that finds an existing marker **MUST** reconcile it before any further add. For NZBFast, an uncertain response or disappearance after an acknowledged add **MUST** remain distinguishable from definitive rejection. The adapter **MUST NOT** re-add or fall back to another client based solely on an absent marker or a timeout. A held duplicate of the same Download **MUST NOT** overwrite the original job association. The first-live NZBFast workflow **MUST** record `submission_unknown` after an indeterminate add response, or after the first complete observation in which an acknowledged job is absent. A recoverable client error during polling **MUST NOT** count as an absence. _Source: D21; ARC-044; audit findings._

**DLD-015** (MUST) If the payload cannot be fetched because the release is no longer available, or the grab-time content check blocks every media file, the download **MUST** go to `failed` with reason `grab_unavailable` or `grab_content_blocked` respectively, the release **MUST** be blocklisted, and a typed error **MUST** be returned to acquisition so that it can try the next candidate from the same result set. _Source: design/downloads.md §3.5, §3.7._

**DLD-016** (MUST) When a new Download is created with a target `(item, slot)` that is still pending on an older Download in `submitting` or `downloading`, the older target **MUST** be marked `superseded`. When an older Download has no remaining `pending` targets:
- on a public tracker (or Usenet), it **MUST** go to `abandoned(superseded)` with client disposition `remove_data` and no blocklist entry;
- on a private tracker, it **MUST** go to `abandoned(superseded)` with disposition `keep`, leaving the client item running under the seeding manager.
Older Downloads already in `extracting`, `processing` or `importing` **MUST NOT** be superseded; the importer's upgrade check decides. _Source: D41; design/downloads.md §6.2 Q2; open-issues C (Downloads); D20._

_Status, DLD-016._ A better movie or TV release can supersede eligible pending targets while the incumbent is submitting or downloading. A fully replaced Usenet or public torrent download becomes `abandoned(superseded)` without blocklisting; private and privacy-unknown torrents are kept for seeding. Replacing only part of a running TV pack is refused, and published torrent blackhole items cannot be replaced. See `TestSupersessionTVUsenet`, `TestSupersessionMovieTorrents`, `TestSupersessionPackDropsImportingTarget` and `internal/domain/downloads/supersession.go`.

### 3. Download-client abstraction

**DLD-017** (MUST) Every adapter **MUST** implement the core interface:

```go
type Client interface {
    Caps() Caps
    Add(ctx context.Context, req AddRequest) (ClientRef, error)       // idempotent on req.Marker
    List(ctx context.Context, scope ListScope) (Snapshot, error)      // ScopeOurs (category/marker) | ScopeAll
    Remove(ctx context.Context, ref ClientRef, deleteData bool) error // "not found" is success
    Health(ctx context.Context) error
}
```

Optional capabilities **MUST** be separate interfaces discovered by type assertion and gated by `Caps`: `FileSelector` (list files, skip file indexes), `Labeler` (add/remove labels), `Stopper` (stop/start), `Reannouncer`, `GlobPusher` (push excluded-file globs), `SeedLimitSetter`. _Source: design/downloads.md §3.3._

**DLD-018** (MUST) `Caps` **MUST** declare at least: protocol (`torrent | usenet | ddl`); label kind (`none | category | tags | directory`); `FileSelection`; `FileListAtAdd`; `TrackerStatus`; `SwarmCounts`; `LastActivity`; `AltSpeedProbe`; `PerItemSeedLimits`; `ExcludedGlobs`; `ReportsPrivate`; marker kind (`info_hash | nzb_name | file_name | job_id`); `Unpacks` (client repairs and unpacks itself); `Progress`; push kind (`none | completion_hook`). Policies and actions that need a capability the client lacks **MUST** be skipped for that client, and the UI **MUST** show which policies are inapplicable. _Source: design/downloads.md §3.3._

**DLD-019** (MUST) `AddRequest.Payload` **MUST** be one of `TorrentFile | Magnet | NZB | LinkGroups`, so that DDL (P3) uses the same interface. _Source: design/downloads.md §3.3; D11._

**DLD-020** (MUST) `Snapshot` **MUST** carry `OK` and `Complete`. An adapter **MUST** set `Complete=false` when the listing looks collapsed (for example zero items where the previous complete snapshot had many, or a paged listing that ended early). Decisions based on the **absence** of an item (vanished, orphan) **MUST NOT** be taken on a snapshot that is not complete. _Source: design/downloads.md §3.3 (Cleanuparr `ThrowIfTorrentListCollapsed`)._

**DLD-021** (MUST) The adapter **MUST** normalise each item into an `Observation` with:
- `State ∈ {Queued, Metadata, Downloading, Paused, Checking, Completed, Seeding, Stopped, Failed, Warning}` and a typed `StateDetail` (`MissingFiles`, `ClientError`, `DHTDisabled`, …);
- `Downloaded`, `Total`, `Wanted` (after skipped files) bytes; `DownRate`, `UpRate`, `ETA`;
- `Seeders`, `Leechers`, `Ratio`, `SeedingTime`, `LastActivity`, `Private` where supported;
- `Tracker ∈ {OK, Unregistered, Down, Unknown}` from the shared classifier;
- `OutputPath` (local, after path mapping) and `Files` when cheap;
- `FailReason ∈ {None, UsenetRepairFailed, UsenetUnpackFailed, UsenetMissingArticles, Encrypted, DuplicateRejected, DiskFull, Other}`;
- `AltSpeedActive`.
_Source: design/downloads.md §3.3._

**DLD-022** (MUST) Each client **MUST** have one base category (default `bonnyread`) with an optional per-media-kind suffix (for example `bonnyread-tv`), used for client save paths and to scope `List`. Identity **MUST NOT** depend on labels. Lifecycle labels (`bonnyread:seeding`, `bonnyread:failed`, `bonnyread:unlinked`) **MAY** be mirrored as cosmetic tags where the client supports multiple labels, and **MUST NOT** be applied by moving categories. _Source: design/downloads.md §3.3 Labels._

**DLD-023** (MUST) Client selection **MUST** filter by protocol, then by tags (a client with tags needs a matching tag; untagged clients are the fallback), then apply the per-indexer client override, then order by priority group, and round-robin within a group using a cursor stored in the database. The submit job **MUST** try the ordered list and fall back to the next client only on definitive pre-acceptance `Unavailable` or `Rejected`. DLD-014 governs ambiguous results. If every client fails, the Download **MUST** go to `abandoned(client_unavailable)` and the release **MUST** return to evaluation as a `ClientUnavailable` hold (`04-evaluation.md`). _Source: design/downloads.md §3.3 Client selection; O15._

Implementation (DLD-017–DLD-023): `internal/domain/downloads/client` defines `Client`, `Caps`, `AddRequest`, `ListScope`, `Snapshot` (with `OK`, `Complete` and the `Collapsed` heuristic), `Observation` (normalised `State`, typed `StateDetail`, `TrackerStatus`, `FailReason`), the optional capability interfaces, and `Select`/`Advance` for client selection. `TorrentAdapter` covers every qBittorrent-shaped transport (qBittorrent and Qui, Transmission, Deluge, rTorrent) and the blackhole's health transport, with per-kind `Caps`. It reads each item's marker from its save path `<root>/bonnyread/<Download UUID>`, so a category item without that path is unmanaged (DLD-037). `NZBFastAdapter` wraps NZBFast and carries its history-settled verdict (D21, DLD-036) in `Observation.Settlement`. An NZBFast listing without a marker is never `Complete`. The movie torrent workflow and the seeding manager list, match and remove only through the adapter. Selection (`internal/domain/downloads/torrent/selection.go`) runs `Select` over the configured clients. Today each protocol has at most one client (the torrent client and NZBFast), both untagged in priority group 1, so the round-robin cursor never moves and is not persisted, and a fallback to another client cannot happen yet. Capabilities: every external torrent transport reports `DownRate`, `UpRate`, `ETA` (an unestimable ETA is reported as 100 days, so it exceeds any `max_eta`), `LastActivity` (not on rTorrent 0.9.8, which has no getter) and a classified `Tracker` status, and `Caps` carries `Rates` and `Stop` next to the DLD-018 flags. The tracker status is filled for single-torrent listings, which feed the per-download observation; category-wide polls leave it `unknown`. `TorrentAdapter` implements `Stopper`, `Labeler` and `FileSelector` over optional transport interfaces (`TorrentStopper`, `TorrentTagger`, `TorrentFileSelector`), and `Caps` reports exactly what the transport implements: qBittorrent and Qui (torrents/stop with the 4.x pause fallback, tags, torrents/files and filePrio) and Transmission (torrent-stop, labels next to the category label, files-unwanted) have all three and report label kind `tags`; Deluge (pause/resume, file_priorities) and rTorrent (d.stop/d.start, f.priority.set and d.update_priorities) have stop and file selection but no multi-label support, so no `Labeler`. The blackhole has none. The shared tracker classifier (DLD-005) is `internal/domain/downloads/tracker`, with recorded messages per client in its tests. `Reannouncer` is implemented for qBittorrent, Transmission, Deluge and rTorrent (DLD-102). Not implemented yet: `GlobPusher` and `SeedLimitSetter` (interfaces only), and `AltSpeedActive`, which the Transmission client can read but no observation carries; NZBFast reports no rates; the indexer layer does not use the tracker classifier yet; Deluge and rTorrent capability calls are tested against the synthetic servers only.

Implementation (TV torrents): interactive TV episode search covers every interactive indexer, Usenet and torrent. A TV torrent grab goes through the same client selection. The blackhole serves movies only, so a TV torrent needs a torrent client. The grab records the client target and the seed obligation on the Download with its one target (`store.ClaimTVTorrentGrab`). Then `downloadTVTorrent` commits the add intent, adds through the adapter, observes by marker with the no-progress clock, and hands a finished payload under `<root>/bonnyread/<Download UUID>` to the TV import planner. The planner journals one library file for the target (EVL-090). After import, the seeding manager takes over the torrent. Season packs stay Usenet-only. `internal/app/tv_torrent_worker.go`. The automatic TV grab commits a selected single-episode torrent the same way (`commitTVGrab`); with no usable torrent client it refuses with `torrent_client_unavailable` and selection falls back. A TV download failed by a download policy or the file-content check is blocklisted and searched again per the policy's action parameters (DLD-057). Any other failed TV Download blocklists its release unless the failure is a configuration gap (EVL-058). A failed or abandoned TV Download, like a completed TV import, re-evaluates the season's holds at once (EVL-079), so a Fallback hold replaces a failed grab without a new search.

**DLD-024** (MUST) Remote path mappings **MUST** be per client, `(client_id, remote_prefix) → local_prefix`, longest prefix wins. They **MUST** be applied once when an observation is ingested, and inversely when a save path is sent. Import **MUST** receive only local paths. Mappings **MUST NOT** vary per node. _Source: design/downloads.md §3.3; D14._

Implementation: mappings live in the shared `download_path_mappings` table, keyed by client (`torrent` for the movie torrent client, `nzbfast` for NZBFast) and position, and are edited with `GET`/`PUT /api/v1/settings/download-client/path-mappings` and the "Remote path mappings" settings panel. Remote prefixes are absolute POSIX paths and local prefixes absolute local paths, both without `.` or `..` segments; within a client each remote and each local prefix is unique, so both directions are unambiguous, and there are at most 32 per client. Prefixes match on whole path components, and a path no mapping covers is used unchanged. For torrent clients the save path is mapped to the remote form when it is sent, and the listed save and content paths and the free-space path are mapped to local paths when they are read; rTorrent also maps the paths it uses to measure free space and to delete payload. For NZBFast the expected `out_dir` is the remote form of the download root, and an observation's storage path is mapped to a local path. The blackhole runs on its own node and is never mapped. `internal/domain/downloads/pathmap`, `internal/domain/downloads/path_mappings.go`. The DLD-025 check of each mapped root on every node is not implemented yet.

**DLD-025** (MUST) A health check **MUST** verify, per client, that the client is reachable and that each mapped download root exists and is readable on every node (node-scoped check), and raise a typed health issue otherwise (`12-platform.md`). _Source: design/downloads.md §3.3._

**DLD-026** (MUST) The API **MUST** expose `POST /api/v1/download-clients/{id}/notify`, authorised by a scoped API key, which triggers an immediate poll of that client (DLD-007), debounced to at most one poll per 2 s. The body **MUST** be ignored beyond an optional client reference. There **MUST NOT** be a `DownloadedEpisodesScan`-style endpoint (D7). _Source: design/downloads.md §3.3 Polling vs push; D7; contract in `11-api-and-clients.md`._

### 4. Adapters

**DLD-027** (MUST) Phase 1 **MUST** ship these adapters:

| Adapter | Protocol | Current implementation | Marker | Notes |
|---|---|---|---|---|
| qBittorrent (Web API v2 only) | torrent | native (`internal/domain/downloads/qbittorrent`) | info hash | `sync/maindata` incremental listing; tags; file priorities; `excluded_file_names`; reannounce |
| Transmission 4.0.x (RPC v17 only) | torrent | native (`internal/domain/downloads/transmission`) | info hash | labels; `files-unwanted`; reannounce |
| Deluge 2 (Web UI JSON-RPC) | torrent | native (`internal/domain/downloads/deluge`) | info hash | save path per Download; no label plug-in |
| rTorrent 0.9.8 (HTTP XML-RPC) | torrent | native (`internal/domain/downloads/rtorrent`) | info hash | save path per Download; marker in `d.custom1` |
| NZBFast | usenet | native HTTP JSON | `nzbname` = Download UUID | External downloader, with history observations and settled completion (D21, DLD-036) |
| Torrent blackhole | torrent | in-process | file name carries UUID | no progress, no labels, no removal of seeding items |

_Source: design/downloads.md §3.3 Supported clients; analysis/autobrr.md §client table; D5; D40._

_D40 status (2026-12-29):_ the evaluation is finished. Every torrent adapter uses Bonnyread's own client, including qBittorrent (`internal/domain/downloads/qbittorrent`); no library is adopted ([#395](https://github.com/gpdl49/bonnyread/pull/395)).

The Transmission adapter requires daemon RPC authentication and **MUST** reject any RPC version other than 17, including RPC v18 in Transmission 4.1. [Transmission 4.0.6 RPC specification](https://github.com/transmission/transmission/blob/4.0.6/docs/rpc-spec.md) · OPN-210

The current Deluge and rTorrent adapters use native transports (`internal/domain/downloads/deluge`, `internal/domain/downloads/rtorrent`). Deluge connects to a Deluge 2 Web UI (JSON-RPC, Web UI password) that is already connected to its daemon. A daemon swapped behind the same Web UI is not detected as another client [OPN-212]. rTorrent connects to an HTTP XML-RPC gateway of rTorrent 0.9.8 only, with optional Basic credentials that need HTTPS or a loopback address. Neither client has a Bonnyread category: each torrent is identified by its info hash and its save path `<download root>/bonnyread/<Download UUID>` (DLD-022, DLD-034), sent in the client's form through any remote path mapping (DLD-024). A torrent already present in the client is rejected, never adopted. rTorrent never deletes payload data, so Bonnyread deletes it itself, only inside the managed category directory. rTorrent download roots are limited to the characters `A-Z a-z 0-9 _ . / - + @ ~ : %`, because the path travels unquoted in rTorrent command arguments (spaces, commas, quotes, braces, `=` and backslashes would change their meaning); every add reads the directory back before it is confirmed. rTorrent 0.9.8 has no daemon-wide free-space getter, so free space comes from `d.free_diskspace` of a torrent in the managed category directory, and Bonnyread measures the download root itself while there is none.

**DLD-028** (SHOULD) After phase 1, bonnyread **SHOULD** add Aria2 (JSON-RPC, as in autobrr `pkg/aria2`) and Flood adapters behind the same interface. Synology Download Station, RQBit, Tribler and Freebox **MAY** follow on demand. _Source: design/downloads.md §3.3; analysis/autobrr.md._

**DLD-029** (MUST NOT) bonnyread **MUST NOT** implement qBittorrent API v1, SABnzbd, NZBGet, Usenet blackhole, Deluge 1.x, uTorrent, Vuze, Hadouken, NZBVortex or Pneumatic. _Source: design/downloads.md §3.3; analysis/autobrr.md._

**DLD-030** (MUST) A blackhole client **MUST** write the `.torrent` into its watch folder, named with the Download UUID, and **MUST** detect completion from its completed folder only after the entry's total size has been stable for `settle_seconds` (default 60). Only `max_age` and import-related policies apply to blackhole downloads, and their retention axis stays `none`. _Source: design/downloads.md §3.3 Blackhole; O19._

The blackhole is the `blackhole` torrent client mode. It is node-local: only the node that saved it can run it, and saving pins the device and inode of both folders on that node. The owner identity is two UUIDs that never come from the shared database: by default the node UUID is a name-based UUID of the registry node ID (`BONNYREAD_NODE_ID`, PLT-025) and the namespace UUID is random, kept in `BONNYREAD_STATE_DIR/blackhole-namespace`; `BONNYREAD_BLACKHOLE_NODE_ID` and `BONNYREAD_BLACKHOLE_NAMESPACE_ID` override both. A node with a new state directory gets a new namespace and must save the blackhole again. The folders must be canonical, disjoint directories, and the completed folder must be inside the download root. The external client must place each finished payload in the completed folder as `<Download UUID>` or `<Download UUID>.<extension>`; most clients name output after the torrent, so this needs client-side configuration or a script. Submission commits a fenced intent before it publishes the file and never publishes twice; a settled entry is revalidated before import, which hardlinks or copies, so nothing is removed from either folder. Magnets are rejected unless `saveMagnetFiles` is on; then a magnet is published the same way as `<Download UUID>.magnet`, a file holding the magnet URI, for clients set up to load magnet files. The `max_age` policy (DLD-054, DLD-059) is the `max_age` download policy in scope; the per-blackhole settings `maxAgeSeconds` (default 7 days, 0 for none) and `maxAgeAction` write the default one: its clock is the wall time since the grab, read from the Download's UUIDv7. `notify` (the default) keeps waiting with detail `max_age` and sends one `download.manual_interaction_required` notification when the condition first appears; `fail` fails the download, blocklists the release and searches again for automatic grabs. Neither removes anything from either folder. Implementation: `internal/domain/downloads/blackhole`, `internal/platform/store/blackhole*.go`, `internal/domain/downloads/torrent_blackhole.go`.

**DLD-031** (MUST) [P3] The DDL downloader **MUST** be an in-process `Client` whose `Add` takes `LinkGroups`. Host plug-ins (WASM, D15) and native host drivers **MUST** only **resolve** a link into a URL, request headers, cookies and quota information; the core **MUST** stream the bytes itself. _Source: A11; D11; design/downloads.md §3.9.4._

**DLD-032** (MUST) [P3] Each DDL transfer **MUST** run as a durable job with a heartbeat, streaming to `<staging_root>/<uuid>.partial` with HTTP `Range` resume, so that another node can resume it after the job is reclaimed. It **MUST** report observations through the same `Observation` struct without a poll. On success the payload **MUST** be treated as `owned` (DLD-083). _Source: design/downloads.md §3.9.4; A1._

**DLD-033** (MUST) [P3] DDL failures **MUST** be handled as follows:
- `link_dead`: try the next link in the group, then the next group;
- all groups dead: `failed(ddl_no_working_links)`, blocklist the release by `(indexer, guid)`;
- `host_quota`: **not a failure**. Every queued or running transfer for that host **MUST** be paused with `next_attempt_at` set to the quota reset time from the shared budget service (`03-acquisition.md`);
- `cf_challenge` with no solver configured: `import_blocked(ddl_challenge)` with a notification.
_Source: design/downloads.md §3.9.4; design/acquisition.md (host quotas use the budget service)._

### 5. Polling, matching and observation

**DLD-034** (MUST) A client item **MUST** be matched to a Download only by `(client_id, client_ref)` or by marker. Titles **MUST NOT** be parsed to identify items. _Source: design/downloads.md I1._

**DLD-035** (MUST) Each client **MUST** be polled on an adaptive interval: **fast** (default 5 s) while it has downloads in `submitting`, `downloading` or `extracting`, or while a UI is subscribed to the queue; **slow** (default 60 s) otherwise; **seeding-only** (default 300 s) when it holds only seeding items. A grab, a user action or a push hint **MUST** trigger an immediate poll, debounced by 2 s. _Source: design/downloads.md §3.3._

Implementation (DLD-035): the torrent client has a `dlclient.poll:movie` schedule row (job `download_client_poll`, `high` priority), created and deleted with the client and checked at boot. Each run lists bonnyread's category through the adapter. It then sets the row's `next_run_at` from `dlclient.PollInterval`: fast (5 s) while a Download on the client is in `submitting`, `submission_unknown`, `duplicate_held` or `downloading`; seeding-only (300 s) when the client holds only payloads past import; slow (60 s) otherwise. Per-download observation jobs still poll their own item every 2 s while it is downloading, which a grab starts immediately. NZBFast has its own row, `dlclient.poll:nzbfast`, created at boot when NZBFast is configured and deleted when it is not. NZBFast cannot list every item with the guarantees absence needs, so each run checks that it answers (`mode=version`) on the fast band while a Download without a torrent target is in flight and the slow band otherwise. In blackhole mode the `dlclient.poll:movie` run checks the blackhole's folders. Both mark their client degraded while it cannot be reached (DLD-053), which freezes condition clocks for NZBFast Downloads too, and count in the poll metrics. Not implemented yet: the "UI subscribed" fast-band trigger, per-client band overrides (`poll_*_s`), the push-hint endpoint (DLD-026). Each listing counts in the per-client poll latency and error metrics (DLD-123). Client actions (DLD-119) run as their own idempotent `client_action` River jobs (`default` queue, high priority, five attempts, unique by arguments while pending), enqueued in the transaction that decides them: policy `stop` and `relabel`, the DLD-102 reannounce and DLD-064 file skips. Any node may run them; hash actions on an item the client no longer holds succeed, and an action for a client that is gone or no longer supports it is cancelled. When a policy action fails its last attempt, the job records `policy_<action>_failed`, ends the condition's episode so the next observation can fire it again, and clears `stopped_by_policy` for a stop. Per-download observation still polls each item while it downloads. Removal already ran as the `client_cleanup` job. `internal/domain/downloads/download_client_poll.go`, `internal/domain/downloads/download_client_actions.go`.

**DLD-036** (MUST) Completion **MUST** be settled before import. A torrent in `Checking` is incomplete, and torrent blackhole uses DLD-030. NZBFast import requires matching authoritative history, completed post-processing, no pending move, no password lock or unpack block, and a validated path within the configured download root. A missing required observation leaves completion unresolved. File presence alone is insufficient. _Source: D21; audit findings._

_Status, DLD-055 (D39)._ A confirmed NZBFast password lock or native client failure fails the pack without prompting. The failure is classified and blocklisted when eligible; native failures during a known outage do not blocklist. Automatic redownload queues only still-wanted gain episodes, subject to the recurrence guard. A manual pack does not automatically search again on that failure path unless it superseded a running download (`internal/kinds/tv/pack_worker.go`). `TestTVPackFailureQueuesOnlyWantedGains` covers ordinary manual grabs, and `TestSupersessionPackNotificationsAndFailure` covers failed replacements. Torrent packs use the same failure and redownload rules (D45). A failed or superseded private pack stays with the torrent client while its captured obligation is outstanding (`TestTVTorrentPackFailureAndSupersession`).

**DLD-037** (MUST) Items in bonnyread's category without a bonnyread marker **MUST** be listed as `unmanaged` in the queue view and **MUST** be ignored by policies, the seeding manager and orphan housekeeping (they are claimed content). _Source: design/downloads.md §3.5 Foreign items._

**DLD-038** (MAY) In phase 1 the user **MAY** "adopt" an unmanaged item, which creates a Download with targets chosen through the importer's manual matching (`06-import.md` IMP-043). If adoption is not built in phase 1, the replacement is manual import from the item's path. [OPN-015] _Source: design/downloads.md §6.2 Q9; open-issues C (Downloads)._

Implementation (DLD-037, DLD-038): `GET /api/v1/settings/download-client/unmanaged` (`settings:read`) lists, live from the torrent client, the items in bonnyread's category whose save path does not carry a Download UUID, with the item's local path. Unmanaged items are never matched to a Download, so policies, the seeding manager and housekeeping never act on them. Adoption is not built in P1. The replacement is manual import from the item's path (OPN-015). The queue view does not show the list yet. `internal/domain/downloads/download_unmanaged.go`.

**DLD-039** (MUST) A managed item that is missing from at least 3 consecutive **complete** snapshots spanning at least 3 minutes **MUST** become `abandoned(vanished)` if it was in `submitting` or `downloading`, or **MUST** set `retention=vanished` if it was past `downloading`. A blocklist entry or search **MUST NOT** follow. An unreachable client yields no complete snapshot, so nothing vanishes during a client outage. DLD-014 governs unresolved NZBFast submission outcomes. The first-live NZBFast workflow **MUST** retain unresolved submissions as `submission_unknown` until an exact observation or operator resolution. Pruned history and uncertain post-restart identity do not resolve uncertainty. _Source: design/downloads.md §3.5 Vanished._

Implementation (DLD-039): the torrent client's poll job applies each usable listing (OK, complete, not collapsed, and not the first after a restart) to the Downloads the client should hold: `downloading`, or `imported`/`failed` with `retention=seeding`, without a pending removal. Presence is by marker, so an item re-added under a new hash is not absent. A missing Download records an absence (`RecordDownloadAbsence`), a listed one clears its run, and the store vanishes it after 3 absences spanning 3 minutes; each Download commits on its own and a CAS miss skips only that row. The seeding manager no longer vanishes on a single missing listing: it records an absence the same way and checks again within a minute. The movie observer stops on any terminal phase, so an abandoned Download's job ends. A vanished TV Download re-evaluates at once the season holds covering its episodes (EVL-079), and the season evaluation no longer counts abandoned Downloads as in-flight incumbents, so a Fallback hold replaces a vanished or abandoned grab without a new search. Downloads still `submitting` keep their marker reconcile; NZBFast and blackhole have no client-wide complete listing yet, so absence is not detected for them.

### 6. Phase and retention state machines

**DLD-040** (MUST) `Download.phase` **MUST** take exactly the values `submitting`, `downloading`, `extracting`, `processing`, `importing`, `import_blocked`, `imported`, `failed`, `abandoned`. The first-live NZBFast workflow also uses `submission_unknown` and `duplicate_held` for observations that need reconciliation. `imported`, `failed` and `abandoned` are terminal. `processing` is the external processing hold (§10). _Source: design/downloads.md §3.5; D20._

**DLD-041** (MUST) `Download.retention` **MUST** take exactly the values `none`, `active`, `seeding`, `stopped`, `removed`, `vanished`, and **MUST** change independently of phase. A failed private torrent **MAY** keep seeding; an imported torrent **MAY** be dead. _Source: design/downloads.md §3.1.2, §3.5._

**DLD-042** (MUST) Allowed phase transitions:

| From | To | Trigger |
|---|---|---|
| submitting / downloading / import_blocked | submission_unknown / duplicate_held | first-live NZBFast unresolved outcome or observed duplicate hold (DLD-014) |
| submission_unknown / duplicate_held | downloading / importing / import_blocked / failed | first-live NZBFast complete observation of exact associated work (DLD-014, DLD-036) |
| submitting / downloading | importing / import_blocked | first-live NZBFast reconciliation observes terminal or blocked history directly |
| import_blocked | downloading | first-live NZBFast recovery observes active queue, retry, or move |
| submitting | downloading | client acknowledgement or poll reconciliation (DLD-014) |
| submitting | failed | `grab_unavailable`, `grab_content_blocked` |
| submitting | abandoned | `client_unavailable`, `user_ignored`, `superseded` |
| downloading | extracting | settled completion and extraction needed (DLD-068) |
| downloading | processing | settled completion, no extraction, a processing rule matches (DLD-076) |
| downloading | importing | settled completion, no extraction, no processing rule |
| downloading | failed | policy `fail`, immediate condition, client `FailReason`, post-metadata content check, user fail |
| downloading | abandoned | `vanished`, `superseded`, `user_ignored` |
| extracting | processing / importing | extraction success |
| extracting | failed / import_blocked | typed extraction error (DLD-073) |
| processing | importing | all held files marked ready (DLD-079) |
| processing | import_blocked / failed | files marked failed, or timeout (DLD-080) |
| importing | importing | transient retry at `next_attempt_at`, or accepted override |
| importing | imported / failed / import_blocked | reason policy (DLD-086) |
| import_blocked | importing | user action (retry, supply password, manual import), space freed, or fixed configuration |
| import_blocked | failed | `fail_after_seconds` elapsed, or user fail |
| any non-terminal | failed / abandoned | user fail / user ignore |

Any transition not in the table **MUST** be rejected. _Source: design/downloads.md §3.5._

**DLD-043** (MUST) Every phase transition **MUST** be a compare-and-swap on `(id, version, phase)` that increments `version`, and the follow-up job (extract, import, client action, search intent) **MUST** be enqueued in the same transaction. A CAS that affects zero rows **MUST** be treated as "someone else moved it" and its side effects discarded. _Source: design/downloads.md §3.5 Transition rules; `12-platform.md` job queue as outbox._

**DLD-044** (MUST) Writers per phase band: the client poll job writes all observation and clock fields and the transitions out of `submitting`, `submission_unknown`, `duplicate_held` and `downloading`; extraction jobs write transitions out of `extracting`; the processing-hold handler writes transitions out of `processing`; import jobs write transitions out of `importing`; user actions **MAY** write any transition allowed in DLD-042. _Source: design/downloads.md §3.5._

**DLD-045** (MUST) Retention transitions: `none → active` on client acknowledgement; for torrents `active → seeding` when the item completes; `seeding → stopped | removed` only by the seeding manager or a user action; for Usenet and DDL `active → removed` (or `none`) after import or failure per the client's removal setting; any value `→ vanished` per DLD-039. `Download.data_deleted` **MUST** record whether a removal deleted payload data. _Source: design/downloads.md §3.5, §3.10._

**DLD-046** (MUST) Housekeeping **MUST** raise an alert (not change state) for any download whose phase has not changed for longer than a ceiling: `submitting` > 30 min, `extracting` > 12 h, `importing` > 24 h, `processing` beyond its rule's timeout plus 1 h. An unresolved NZBFast submission or completion **MUST** also raise an alert after the configured time and clear it on resolution (D41). DLD-014 prohibits repeating an uncertain add. [OPN-012] _Source: design/downloads.md §3.11 step 4._

Implementation (DLD-046; [#486](https://github.com/gpdl49/bonnyread/pull/486)): a health check runs every minute and only reads stored state; it never calls a client or starts work. `downloads.unresolved` covers the phase ceilings and unresolved NZBFast work. `downloads.cleanup_blocked` covers removals from a download client that stay pending. Each issue shows a count and up to three Download IDs, and clears when the condition ends.

The time for unresolved NZBFast work and pending removals is `BONNYREAD_DOWNLOAD_UNRESOLVED_AFTER` (default `1h`, at least `1m`). Downloads from before this version start their clock when the check first sees them. During an outage of the affected route or client (DLD-053), new alerts for the work it blocks wait; a changed download client still alerts.

### 7. Multiple slots per download (D20)

**DLD-047** (MUST) Each `DownloadTarget` **MUST** carry `item_id`, `slot_id`, `outcome ∈ {pending, imported, not_wanted, rejected, skipped, superseded}`, the typed rejection reason when rejected, and the resulting `media_file_id` when imported. A Download **MUST NOT** have a single `slot_id` column; its slots are the set of its targets' slots. _Source: D20; design/downloads.md §3.4 (DownloadTarget), §6.1 item 5 (superseded)._

_Status, DLD-047._ `TestSupersessionTVKeepsOtherTarget` verifies independent supersession. `TestTVPackKeepsNonGainFiles` checks that an episode skipped at import is recorded as `rejected` with a typed reason, independently of imported siblings.

**DLD-048** (MUST) Queue views, history, failure counting, the recurrence guard and redownload **MUST** work per `(item, slot)` target, not per Download. A Download targeting slots A and B appears in the queue of both slots. _Source: design/downloads.md I8, amended by D20._

> **Status (DLD-048):** implemented. `GET /api/v1/download-targets` is the per-target queue (`view=queue`) and history (`view=history`), filtered by `itemId` and `slotId`; each row has the (item, slot)'s failure count in the recurrence window and a `redownloadable` flag. `POST /api/v1/download-targets/{targetId}/redownload` queues a `redownload` intent for one pair behind the recurrence guard. Failure-handler redownloads and the recurrence guard already count per target (DLD-089, DLD-093). The web dashboard shows these per slot. The older per-Download lists (`/api/v1/activity`, `/api/v1/tv/downloads`) remain.

**DLD-049** (MUST) At import, one `ImportRequest` **MUST** carry every pending target of the Download, and the importer **MUST** place the payload into every targeted slot that accepts it, each as its own library file (`06-import.md` IMP-037). Targets are resolved independently: one slot **MAY** import while another rejects. _Source: D20; open-issues B1(a)._

**DLD-050** (MUST) After import, each slot's file **MUST** be upgraded, deleted and unlinked independently. A later upgrade in slot A **MUST NOT** affect slot B's file or the payload's link from slot B. _Source: D20 ("upgrades independently")._

_Status, DLD-050._ A pack upgrades only eligible episode targets. If a file has links to a non-gain episode or another slot, it stays intact. `TestTVEpisodeUpgradePreservesSharedFile` and `TestTVPackKeepsNonGainFiles` cover single and pack imports.

### 8. Time-based policies

**DLD-051** (MUST) On each poll with a complete snapshot, for each download in `downloading` the poll job **MUST** update the condition clocks as follows:

```
Δ = min(now − observed_at, 2 × poll_interval)          // outage gaps never count
if network_degraded or client.degraded: Δ = 0
active := obs.State ∈ {Downloading, Metadata} or (obs.State == Warning and detail is stalled)
if active:
    if obs.Downloaded − progress_mark_bytes ≥ min_progress: no_progress_s = 0; progress_mark_bytes = obs.Downloaded
    else:                                                    no_progress_s += Δ
    metadata_s = obs.State == Metadata ? metadata_s + Δ : 0
    slow_s     = (mean DownRate over window < min_speed and !(ignore_alt_speed and obs.AltSpeedActive)) ? slow_s + Δ : 0
    slow_eta_s = (obs.ETA > max_eta) ? slow_eta_s + Δ : 0
unregistered_s = obs.Tracker == Unregistered ? unregistered_s + Δ : 0
no_seeders_s   = (Caps.SwarmCounts and obs.Seeders == 0) ? no_seeders_s + Δ : 0
```

Paused and client-queued items **MUST** freeze the clocks (no increment, no reset). `min_progress` **MUST** be the smallest `min_progress_bytes` among the policies in scope for the download. The same clock rule **MUST** drive the seeding-time inactivity counter `inactive_s` when the client lacks `LastActivity`. _Source: design/downloads.md §3.6 Clocks; I9._

**DLD-052** (MUST) "Stalled" **MUST** be defined as the `no_progress` condition over bonnyread's observed bytes, identically for every client. Client state strings **MUST** be used only to decide whether a clock runs. _Source: design/downloads.md §3.6._

**DLD-053** (MUST) The health subsystem **MUST** expose `network_degraded` (connectivity probes) and per-client `degraded` (failed or incomplete snapshots); either **MUST** set Δ = 0. There **MUST NOT** be a separate connectivity gate or strike counter. _Source: design/downloads.md §3.6 Health gate; `12-platform.md`._

Implementation (DLD-053; [#474](https://github.com/gpdl49/bonnyread/pull/474)): Health reports degradation per node and outbound route, and per download client.

- A probe resolves, connects and completes TLS to services that are already configured, over their normal route. It sends no application request, credentials or library data. An outage needs failures at two or more independent hosts of the route. With less evidence the state is informational and downloads behave as if the network works.
- During an outage the observation clocks (DLD-051), the reannounce attempts and the seeding manager's unregistered clock stand still. After recovery they continue from where they were, with at most two poll intervals added for the first step.
- Maximum age keeps counting wall time, but its action waits for recovery. Conditions that prove a failure (DLD-055) still fire at once. An automatic stop or removal needs a fresh healthy probe.
- An outage seen during an NZBFast download is recorded in its history. If NZBFast later reports a failure, the Download can end without its release being blocklisted.

**DLD-054** (MUST) `DownloadPolicy.condition` **MUST** be one of:

| Condition | Clock / test | Applies |
|---|---|---|
| `no_progress` (stalled) | `no_progress_s` | torrent, DDL |
| `metadata` (metadata stuck) | `metadata_s` | torrent (magnets) |
| `slow_speed` | `slow_s` with params `min_speed`, `window_seconds`, `ignore_when_alt_speed` | torrent, usenet |
| `slow_eta` | `slow_eta_s` with param `max_eta` | torrent, usenet |
| `unregistered` | `unregistered_s` while downloading | torrent with `TrackerStatus` |
| `no_seeders` | `no_seeders_s` | torrent with `SwarmCounts` |
| `max_age` | wall time since `grabbed_at` | any; the only one for blackhole |
| `import_blocked` | time in `import_blocked`, optionally restricted to a reason class | any |
| `extract_failed` | time in `import_blocked` with an extraction reason | any |

_Source: design/downloads.md §3.4 DownloadPolicy, §3.6._

**DLD-055** (MUST) These conditions **MUST** fire at once without a policy: `all_files_skipped` (the item completes with zero wanted bytes, DLD-064); a client `FailReason` other than `None`; `Encrypted`. Each **MUST** fail the download with the corresponding reason, blocklist it and request a redownload (DLD-089). _Source: design/downloads.md §3.6 Evaluation step 4, §3.7; O4._

**DLD-056** (MUST) For each download, the evaluator **MUST** collect enabled policies whose scope matches (protocols, privacy `public | private | any`, indexers, clients, tags, media kinds, completion band `(min, max]` percent, size bounds) and **MUST** keep, per condition, the matching policy with the highest priority. A policy fires when its clock reaches `after_seconds`. _Source: design/downloads.md §3.6 Evaluation._

**DLD-057** (MUST) Policy actions **MUST** be:

| Action | Effect |
|---|---|
| `fail` | the failure handler with `{blocklist, search, client_disposition}` from `action_params` (DLD-089) |
| `notify` | emit `download.attention{condition}` once per condition episode; the episode ends when the clock resets |
| `stop` | stop the item in the client (`Stopper`); the phase is unchanged and `stopped_by_policy` is set |
| `relabel` | add a cosmetic label (DLD-022) |

_Source: design/downloads.md §3.6 Actions._

**DLD-058** (MUST) The default `client_disposition` for `fail` **MUST** be `remove_data` for public torrents and Usenet, and `keep` for private torrents. A kept private item **MUST** pass to the seeding manager with `phase=failed`. _Source: design/downloads.md §3.6; O14; I6._

**DLD-059** (MUST) A fresh installation **MUST** seed these policies (values tunable, not hard-coded):

| Condition | Scope | Threshold | Action |
|---|---|---|---|
| metadata | torrent, any privacy | 1 h | fail (blocklist, search) |
| no_progress | torrent, public | 6 h, min progress 50 MB | fail (blocklist, search, remove_data) |
| no_progress | torrent, private | 24 h, min progress 50 MB | fail (blocklist, search, keep) |
| unregistered | torrent, while downloading | 1 h | fail (blocklist, search) |
| slow_speed / slow_eta | — | disabled | — |
| max_age | blackhole | 7 d | notify |
| import_blocked (needs_user) | any | 0 | notify; no auto-fail |

[OPN-012] _Source: design/downloads.md §3.6 Default policy set; open-issues C (Downloads: default timeouts tuned in beta)._

**DLD-060** (MUST) Simulate mode **MUST** be available globally and per policy. In simulate mode the evaluator's actions **MUST** be recorded as `DownloadEvent{type=would_<action>}` and side effects (client call, phase change, blocklist, search intent) **MUST NOT** happen. _Source: design/downloads.md §3.6 Simulate mode; O18._

**DLD-061** (SHOULD) The queue API **SHOULD** expose each running clock with the threshold of the policy that would fire (for example "no progress for 5 h 40 min; fails at 6 h"). _Source: design/downloads.md §4.1 step 9._

Implementation (DLD-051–DLD-061): `internal/domain/downloads/policy` holds the pure evaluator (DLD-006). `Advance` steps the clocks with Δ = min(elapsed, 2 × poll interval), freezes them for paused, queued, checking and stopped items, rebases `no_progress` when the downloaded count falls, and keeps a bucketed speed window for `slow_speed`. `Select` keeps the highest-priority matching policy per condition; `Evaluate` fires each action once per condition episode, and a real `fail` wins over the rest. The clocks, the speed window, the episodes and `blocked_since` are columns on `downloads`. Policies are `download_policies` rows with a global simulate flag (`download_policy_settings`), seeded by migration with the DLD-059 defaults (the stall thresholds come from the torrent client's old `stall_*_seconds` when one exists), and edited with `GET`/`PUT /api/v1/settings/download-policies`. Saving the torrent client's seeding stall settings rewrites the two `no_progress` defaults. `applyDownloadPolicy` (`internal/domain/downloads/download_policy.go`) runs on every observation of a movie or TV download, torrent or NZBFast, and records every action as a `DownloadEvent` (`GET /api/v1/downloads/{downloadId}/events`); simulated actions are `would_<action>`. `fail` honours `blocklist`, `search` (a `redownload` search intent per target, behind the recurrence guard) and `client_disposition` (default per DLD-058: a kept private torrent passes to the seeding manager); `notify` publishes `download.attention` once per episode, except an `import_blocked` policy at 0 s, which coincides with the DLD-088 `download.manual_interaction_required` notification and only records its event. The movie queue reports `policyClocks` (DLD-061). Per-client `degraded` comes from failed or unusable client snapshots. `slow_speed`, `slow_eta` and `unregistered` apply to clients whose `Caps` report `Rates` and `TrackerStatus` (every external torrent client); `stop` and `relabel` go through the adapter's `Stopper` and `Labeler` when `Caps` report them (`Stop`, label kind `tags`), and are recorded as `policy_skipped` otherwise (relabel on Deluge and rTorrent, both on the blackhole and NZBFast). Not implemented yet: the `network_degraded` probe, and policies for season packs, whose worker does not call the evaluator. NZBFast items are removed by the `client_cleanup` job (DLD-104), not by the policy evaluator. Blackhole `max_age` is evaluated through the policy engine: saving the blackhole settings writes `maxAgeSeconds` and `maxAgeAction` onto the default `default-blackhole-max-age` policy (0 disables it; `fail` blocklists and searches again), which can also be edited directly. An `import_blocked` download's reason class comes from the typed rejection code its detail stands for (`importpipeline.DetailCode`, DLD-084). Each firing counts in `bonnyread_download_policy_firings_total{condition,action}` (DLD-123), simulated ones as `would_<action>` and a content failure as `content_blocked`.

### 9. File-content policy

**DLD-062** (MUST) There **MUST** be one `FileContentPolicy` per media kind, in `denylist` or `allowlist` mode, with rules as globs or `regex:` patterns in the Cleanuparr list format (importable, optionally refreshed from a `source_url`), and `on_blocked ∈ {skip_files, fail_if_all, fail_if_any}`. File classes (media, extra, archive, sample, executable, dangerous, other) **MUST** come from the import layer's extension registry (`06-import.md` IMP-005). _Source: design/downloads.md §3.7._

**DLD-063** (MUST) Checkpoint 1, at grab (in `submitting`), when the file list is known (`.torrent`, Newznab `files` attributes, or NZB file subjects): if every file of the media class is blocked, the download **MUST** fail with `grab_content_blocked` per DLD-015; otherwise blocked file indexes **MUST** be recorded as `DownloadFile.verdict=skip`. _Source: design/downloads.md §3.7 item 1._

**DLD-064** (MUST) Checkpoint 2, after metadata (magnets; and immediately after `Add` for `.torrent` files): with `FileSelection`, the adapter **MUST** skip the blocked files; without it, `on_blocked` applies (`fail_if_any` fails; otherwise accept). A download that completes with zero wanted bytes **MUST** fail with `all_files_skipped`. _Source: design/downloads.md §3.7 item 2._

**DLD-065** (MUST) Checkpoint 3, at import, is the importer's class-based rejection (`DangerousFile`, `ExecutableFile`, `UserRejectedExtension`; `06-import.md` IMP-006); these codes map to reason class `content_blocked` (DLD-084). _Source: design/downloads.md §3.7 item 3._

**DLD-066** (MUST) The archive class **MUST NOT** be treated as blocked content when extraction is enabled for the download's client. Comic archives (`cbz`, `cbr`, `cb7`) **MUST** be treated as media containers for comics, and never extracted or blocked. _Source: design/downloads.md §3.7._

**DLD-067** (MAY) A policy with `push_to_client=true` **MAY** push its deny globs to qBittorrent `excluded_file_names`. The push **MUST** be idempotent by content hash stored on the client row. _Source: design/downloads.md §3.7._

Implementation (DLD-062–DLD-066): file classes come from `internal/domain/importing/fileclass` (IMP-005). `file_content_policies` holds one row per media kind, seeded as a denylist of the Cleanuparr malware patterns with `skip_files`, and edited with `GET`/`PUT /api/v1/settings/file-content-policies`; rules use the Cleanuparr list format (`policy.ParseList`). The grab-time check (`contentCheck`) runs for a fetched `.torrent` (movie and TV) and for an NZB's file subjects before submission. It records each file as a `download_files` row with its class and verdict and a `content_checked` or `content_blocked` event, fails a grab whose media files are all blocked with `grab_content_blocked`, and applies `on_blocked` at once for clients without `FileSelection`. With `FileSelection`, checkpoint 2 runs from the per-download observation once the client has the metadata (`torrentContentAfterMetadata`): a magnet's file list is read from the client and checked the same way, and the files whose verdict is not `allow` are skipped in the client, for magnets and `.torrent` files alike; a `content_applied` event records that it ran. A content failure blocklists the release and searches again. Executables and dangerous files are always denied; samples are skipped; archives are not blocked when the client unpacks. Not implemented yet: the check on season-pack NZBs (`internal/app/tv_pack_worker.go` does not call `contentCheck`), Newznab `files` attributes, refreshing rules from `source_url`, and the DLD-067 push (`push_to_client` is stored only).

### 10. Extraction and staging

**DLD-068** (MUST) On settled completion the poll job **MUST** decide whether extraction is needed: the client's `extraction` mode is `always`, or `auto` and the client does not `Unpacks`; **and** `xtractr.FindCompressedFiles(output_path)` finds archives that are not media containers for the media kind. If needed, it **MUST** CAS to `extracting` and enqueue an `extract` job; otherwise it continues per DLD-042. _Source: design/downloads.md §3.8 Trigger._

**DLD-069** (MUST) Extraction output **MUST** go to `<staging_root>/<download_uuid>/`, never into the client's download folder. A staging root **MUST** exist on the same filesystem as each library root folder that a download may import into (default `<root>/.bonnyread-staging`, configurable per root). The payload in the client **MUST NOT** be modified. _Source: design/downloads.md §3.8; A5._

**DLD-070** (MUST) Every extraction attempt **MUST** first delete `<staging_root>/<uuid>` and `<uuid>.partial`, extract into `<uuid>.partial/`, and rename it to `<uuid>/` only on success, so that import never sees partial output and a crashed attempt leaves nothing behind. _Source: design/downloads.md §3.8; I7._

**DLD-071** (MUST) Before extracting, the job **MUST** check `need + reserve ≤ free(staging_root)`, where `need` is the uncompressed size from RAR, 7z or zip headers, or archive size × 1.1 when headers give none. If the check fails the download **MUST** go to `import_blocked(disk_full)` and be retried when the free-space health check clears or the user retries. _Source: design/downloads.md §3.8 Job step 1._

**DLD-072** (MUST) Extraction **MUST** use `golift.io/xtractr` (MIT, a pinned tagged release) with: passwords tried in the order per-indexer password, global password list, `{{password}}` in the release name; limits `MaxBytes` per media kind (defaults TV 20 GB, movie 75 GB, music 4 GB, book 1 GB), `MaxFiles` 1000, `MaxRatio` 5, `MaxNested` 8, `ExtrasMaxDepth` 3; progress reported to the queue (SSE). Jobs **MUST** run in the `io` queue with a default parallelism of 1 per node. _Source: design/downloads.md §3.8 Job step 2; `12-platform.md` queues._

**DLD-073** (MUST) Extraction errors **MUST** be typed:

| Reason | Class | Default |
|---|---|---|
| `extract_io` | transient | retry ×3 with backoff 5 min, 20 min, 1 h, then fail |
| `extract_corrupt` (CRC, truncated or missing volume) | permanent | fail + blocklist + search |
| `extract_password_required` | needs_user | `import_blocked`; a user-supplied password retries |
| `extract_limit_exceeded` | permanent | fail + blocklist |
| `extract_unsupported` | needs_user | `import_blocked` |
| `disk_full` | transient | `import_blocked` until space is available |

_Source: design/downloads.md §3.8 step 4._

Implementation (DLD-068–DLD-073, 2026-12-27): `internal/domain/downloads/extract` wraps `golift.io/xtractr` v0.10.0. Movie and TV completions, both NZBFast and torrent (including blackhole), pass through `settleCompletion` in `internal/domain/downloads/download_staging.go` before the import hand-off. No client has an `extraction` setting yet, so every client is treated as `auto`: NZBFast unpacks its own payloads and is never extracted, and torrent payloads with archives that are not media containers move to `extracting`, record `output_path` and enqueue an `extract` job on the `io` queue (one worker per node, 6 h job timeout). The staging root is `<download root>/.bonnyread-staging`. That is a deviation from DLD-069's per-library-root default: placement reads sources only under the download root, so staging shares that filesystem, and the existing colocation health check (ARC-058) covers the library. Each attempt deletes `<id>` and `<id>.partial`, checks `need + reserve` against free space (with `MinimumFreeSpace` as the reserve), extracts with the DLD-072 limits (MaxBytes and MaxFiles shared across the download, a bounded nested pass), and renames the partial directory on success. The importer then reads the single video in `<id>/`, which may sit in a subfolder. Errors follow DLD-073: `extract_io` retries after 5 min, 20 min and 1 h, then fails without a blocklist entry. `extract_corrupt` and `extract_limit_exceeded` fail and blocklist; the new search comes from the existing failure handling (movie fallback promotion, TV hold re-evaluation), not from an extra search. `extract_password_required` and `extract_unsupported` go to `import_blocked`. `disk_full` goes to `import_blocked` and retries every 15 min. Every failure publishes `download.extraction_failed`. The metrics `bonnyread_download_extraction_bytes_total`, `bonnyread_download_extraction_seconds` and time in phase are fed. Housekeeping task `downloads.staging` removes the staging directories of terminal downloads. Gaps: no per-client `extraction` mode, no per-indexer or global password list (only `{{password}}` in the release name), no user path to supply a password and retry, no extraction progress over SSE, no `download.extraction_started`/`completed` events, and season-pack Downloads (D30) skip extraction: packs are Usenet only and NZBFast unpacks its own payloads, so `settleCompletion` would never extract one.

**DLD-074** (MUST) [P2] For music, a FLAC+CUE image **MUST** be split as an extraction sub-step (xtractr) whose output feeds the music importer directly. _Source: design/downloads.md §3.8._

### 11. External processing hold (D20)

**DLD-075** (MUST) Users **MUST** be able to define `ProcessingRule`s (name, enabled, priority, scope over media kinds, slots, tags, indexers, clients and protocols; `timeout_seconds`; `on_timeout`; `on_failed`). No rule exists by default. _Source: D20 (import-time processing); open-issues B6(a)._

**DLD-076** (MUST) When a download completes (after extraction, if any) and at least one enabled ProcessingRule matches, the download **MUST** CAS to `processing` instead of `importing`. The highest-priority matching rule applies. _Source: D20._

**DLD-077** (MUST) Before emitting the hold event, the payload's media-class files **MUST** be available in a bonnyread-owned working directory `<staging_root>/<uuid>/`: extraction or DDL output is already there; otherwise each file **MUST** be copied in by reflink, falling back to a full copy, and **MUST NOT** be hardlinked, because the external tool may rewrite it. The client's copy **MUST NOT** be handed to the tool. After the hold, the payload for import is `owned`. _Source: D20; design/import.md §3.1.5 ("never mutate the source")._

**DLD-078** (MUST) Entering `processing` **MUST** publish a durable `download.processing_requested` event (webhook, script and notification targets per `12-platform.md`) carrying the download id, targets, release snapshot, working directory, the media files (relative path, size, class) and the deadline. _Source: D20 ("emits an event")._

**DLD-079** (MUST) The API **MUST** accept `POST /api/v1/downloads/{id}/processing` from a principal holding `activity:update:processing` (`10-identity-and-access.md` IAM-061), with either a whole-download result `{result: ready|failed, detail?}` or per-file results `{files: [{path, result: ready|failed, detail?}]}`. A file marked `ready` **MAY** have been replaced or renamed inside the working directory; files may be added. When every held file is resolved:
- if all are `ready`, the download **MUST** CAS `processing → importing` and the importer **MUST** discover the working directory afresh (`06-import.md` IMP-004);
- if any is `failed`, the rule's `on_failed` applies (default `import_blocked(processing_failed)` with a notification and no blocklist).
A callback for a download not in `processing` **MUST** return `409 Conflict` without changing state. [OPN-107] _Source: D20 ("resumes when an external tool marks the file ready or failed through the API"); contract in `11-api-and-clients.md`._

**DLD-080** (MUST) If not every held file is resolved by `processing_at + timeout_seconds` (wall-clock database time), the rule's `on_timeout` **MUST** apply: `import_blocked(processing_timeout)` with a notification (default), `fail` (no blocklist), or `import_unprocessed` (continue to import with the files as they are). The default timeout **MUST** be 6 h. [OPN-108] _Source: D20; task scope._

**DLD-081** (MUST) The user **MUST** be able to release a hold manually (import as-is) or fail it from the queue. _Source: D20._

Implementation (DLD-075–DLD-081, 2026-12-27): `internal/domain/downloads/processing` holds rule matching, the working-directory copy and the callback logic. `ProcessingRule` rows are served by `GET/PUT /api/v1/settings/processing-rules` (`settings:read`/`settings:manage`, audited as `processing_rules.updated`). A matching completion is copied into `<staging root>/<id>/` on the `io` queue by reflink (`FICLONE`), falling back to a full copy and never a hardlink; extraction output is held in place. The download then moves to `processing` with `processing_rule_id`, `processing_at`, `processing_deadline` and the held files (JSON on the Download rather than `DownloadFile.processing_result`). The same transaction publishes `download.processing_requested` and schedules a `processing_timeout` job. `POST /api/v1/downloads/{id}/processing` (`activity:update:processing`, scoped by media kind) takes `{result}`, `{files}` or a user's `{manual: import|fail}`. It returns 409 outside `processing`. Once every file is resolved, a `processing_resume` job continues the import from the working directory. A failed file applies `on_failed`; a user fail goes to `failed(processing_user_failed)`. Past the deadline, `on_timeout` applies and `download.processing_timed_out` is published. No processing outcome blocklists. `GET /api/v1/downloads/{id}/processing` returns the hold. The metrics `bonnyread_download_processing_hold_seconds` and time in phase are fed. Gaps: rule scope tags never match (tags are not loaded for downloads); timeouts use node time, not database time; a disk-full extraction retried from `import_blocked` imports without re-checking processing rules (DLD-042 has no `import_blocked → processing`); there is no queue UI for releasing or failing a hold.

### 12. Import hand-off and reason policy

**DLD-082** (MUST) When a download enters `importing`, an `import` job **MUST** be enqueued with an `ImportRequest` (`06-import.md` IMP-002) that carries the Download id, all targets with outcome `pending`, the release snapshot, the source files (from `output_path` or the staging/working directory), the payload ownership, and the overrides already accepted by the reason policy. The importer **MUST** resolve items from the targets, never from the title. _Source: design/downloads.md §3.9.1._

**DLD-083** (MUST) Payload ownership **MUST** be:
- `client_seeding` for a torrent still in its client (transfer **MUST** retain the source);
- `client_done` for a completed Usenet or blackhole item whose client copy will be removed after import (move allowed);
- `owned` for extraction output, DDL output and processing-hold output (move within the staging filesystem).
_Source: design/downloads.md §3.9.1 Payload rules._

**DLD-084** (MUST) Each import rejection code (`06-import.md` IMP-030) **MUST** map to a reason class. The default map **MUST** be the importer's class (`transient → transient`, `permanent → permanent`, `needs_user → needs_user`) with these exceptions:

_Status._ Pack content and sample refusals flow through the download reason policy (DLD-084–086). Tests: `TestTVPackContentChecks`, `TestTVPackImportRefusals` and `TestTVPackRetryRefusalsHTTP`. A separate sample can be excluded while the remaining pack imports.

| Reason class | Codes |
|---|---|
| `content_blocked` | `DangerousFile`, `ExecutableFile`, `UserRejectedExtension`, `NoMediaFiles` (including samples-only payloads) |
| `permanent` | `NoAudioTrack`, `WrongMedium`, `NoSlotAccepts`, `extract_corrupt`, `extract_limit_exceeded` |
| `overridable` | `SampleIndeterminate`, `GrabMismatch`, `FolderMismatch`, `UnverifiedSceneNumbering` |
| `transient` | `FileLocked`, `MinimumFreeSpace`, `RootFolderMissing`, `Unpacking`, `TitleRequired` |
| `needs_user` | `Unparseable`, `UnknownItem`, `AmbiguousMatch`, `SlotAmbiguous`, `DestinationOccupied`, `SourceNotAccessible`, `SourceMissing`, `ProbeFailed`, `extract_password_required`, `extract_unsupported`, `processing_failed`, `processing_timeout` |
| `not_wanted` | `AlreadyImported`, `NotQualityUpgrade`, `NotRevisionUpgrade`, `NotCustomFormatUpgrade`, `ExistingFileCoversMoreItems` |

A user **MAY** override the class or action of a single code with an `ImportReasonPolicy` row. [OPN-109] _Source: design/downloads.md §3.9.2; design/import.md §3.2 stage 6._

**DLD-085** (MUST) Default actions per class:

| Class | Default action |
|---|---|
| `content_blocked` | fail + blocklist + search |
| `permanent` | fail + blocklist + search |
| `overridable` | accept: re-run the import once with the code in `Overrides`; the override **MUST** be recorded in history |
| `transient` | stay in `importing` with `next_attempt_at` backoff 1, 5, 15, 60 min, doubling to a cap of 6 h; after 24 h in total → `import_blocked(transient_exhausted)` + notify |
| `needs_user` | `import_blocked` + notify once (`attention_notified`); auto-fail only if `fail_after_seconds` is set |
| `not_wanted` | the target is `not_wanted`; no blocklist; the payload goes to the seeding manager as unlinked |
| `partial` | see DLD-087 |

_Source: design/downloads.md §3.9.2._

**DLD-086** (MUST) Given an `ImportOutcome`, the download lifecycle **MUST**:
1. if any rejection is `overridable` with action `accept` and that code is not yet in `Overrides`, re-enqueue the import with the code added and stop;
2. if a request-scope rejection is `content_blocked`, fail the download;
3. set each target's outcome (`imported`, `not_wanted`, `rejected(code)`, `skipped`);
4. if every target is `imported`, `not_wanted`, `skipped` or `superseded`, CAS to `imported` (reason `not_an_upgrade` when no target imported);
5. if at least one target is `imported` and at least one is `rejected`, apply the `partial` class;
6. otherwise apply the action of the highest-precedence class among the rejected targets, in the order `content_blocked`, `permanent`, `needs_user`, `transient`.
_Source: design/downloads.md §3.9.2; D20 (per-target outcomes)._

**DLD-087** (MUST) A partial outcome **MUST** keep the imported targets, set the download to `import_blocked(partial)` and notify, until the user acts. A policy option `accept_partial_after` (disabled by default) **MUST**, when set, move the download to `imported` after that duration and return the rejected targets to wanted. [OPN-010] _Source: design/downloads.md §3.9.2, §6.2 Q3; open-issues C (Downloads)._

**DLD-088** (MUST) Entering `import_blocked` **MUST** publish `download.manual_interaction_required` exactly once per blocked episode, with the typed reason and the available actions (retry, manual import, supply password, fail, ignore). _Source: design/downloads.md O3, §3.14._

_Status._ A TV pack emits one blocked notification with the reason for each blocked episode. Retrying the same block does not repeat the message; a changed reason can emit a new one (`TestTVPackBlockNotificationRetry`). Retry, fail and ignore are exposed. Manual import and archive password entry remain DLD-094 gaps.

Implementation (DLD-084–DLD-086): `internal/domain/importing/pipeline` holds the default class map (DLD-084, with `Unparseable` → `needs_user` per OPN-109), the default actions (DLD-085), the `ImportReasonPolicy` row type and `Decide`, which applies DLD-086 steps 1–6 to an `ImportOutcome`. An overridable code is accepted only when the importer can honour it in `Overrides`; otherwise it needs the user, so an accept never loops. The transient backoff (`TransientDelay`: 1, 5, 15, 60 min, then doubling to 6 h, 24 h in total) spaces the movie and TV import retries for `MinimumFreeSpace` and an unavailable root. The import workers still write their stable workflow details (`library_path_conflict`, `episode_unavailable`, …); each detail stands for exactly one code (`importpipeline.DetailCode`). `ImportReasonPolicy` rows are stored in `import_reason_policies` and edited with `GET`/`PUT /api/v1/settings/import-reason-policies` (audited as `import_reason_policies.updated`; the response also lists every code's default class and action). A movie or TV episode import refusal rejects each pending target with its code and goes through `Decide` (`internal/app/import_outcome.go`): `fail` fails the Download and records each target as `rejected(code)`; `not_wanted` (by default `AlreadyImported`, and `NotQualityUpgrade`, `NotRevisionUpgrade` or `NotCustomFormatUpgrade` when the release does not beat the covered slot's files, IMP-032) moves it to `imported(not_an_upgrade)`, marks the targets `not_wanted` and hands a torrent to the seeding manager; `retry` snoozes with the backoff where waiting can help; anything else blocks. A blocked or retrying Download keeps its targets pending, so they still count as in-flight holders (EVL-061). Accepted overrides (DLD-085 `accept`) are honoured for `SampleIndeterminate` only. A movie or TV episode import whose runtime cannot be read goes through `Decide`; when step 1 accepts the code (the default for its `overridable` class), the import goes on without the sample check, and `import.completed` lists the code in `overrides` as the history record. The import does not re-enqueue itself: every attempt re-runs the check and the decision. Other overridable codes (`GrabMismatch`, `FolderMismatch`, `UnverifiedSceneNumbering`) still need the user, because identification does not consult overrides. Per-target import (EVL-090) places one file per target. A refused extra target (for example `DestinationOccupied` when two slots render the same path) is settled `rejected(code)`, or `not_wanted` when its action is `not_wanted` or the code is benign, and the Download still completes `imported`. This is a deliberate deviation from DLD-087's `import_blocked(partial)`: the accept-partial and manual-import actions that would clear it are not built, so the Download would stay blocked, and settling frees the slot for a later grab. Entering `import_blocked` notifies once through the phase change (DLD-088), so no separate `attention_notified` flag is stored. Not implemented (2026-12-27): `fail_after_seconds` (DLD-085) and `accept_partial_after` (DLD-087). TV season packs are Downloads (D30), and their import worker goes through `Decide` too (`internal/app/tv_pack_import_refusal.go`). A planner or placement error that stands for a code (`PartialSeason` for a missing episode, `AmbiguousMatch` for duplicate or mixed-gain videos, `SourceNotAccessible` for an unsafe entry, `DestinationOccupied`, `DestinationInvalid`, `RootFolderMissing`, `MinimumFreeSpace`, …) is refused under the reason policy. `fail` fails the pack, rejects its targets, removes it from NZBFast and blocklists the release; `not_wanted` finishes it `imported(not_an_upgrade)`; `retry` snoozes with the backoff; anything else blocks it, and the reservation retry resumes it. A refusal applies only before the pack has recorded a library file. After that the error keeps River's retry, because refusing would reject targets whose files exist. Before placing a pack file, the importer rechecks its gain and retirement scope. A late non-gain or unsafe shared incumbent yields a typed rejection for the affected target; other safe placements can complete. A partial result retains the NZBFast data (`TestTVPackKeepsNonGainFiles`).

### 13. Failure handling, blocklist and redownload

**DLD-089** (MUST) `Fail(download, reason, opts{blocklist, search, client_disposition})` **MUST**, in one transaction:
1. CAS the phase to `failed`, set `reason`, and write a `DownloadEvent`;
2. if `opts.blocklist` and the reason is not temporary (host quota, client unavailable), insert a Blocklist row (DLD-090);
3. record the client disposition: `remove` or `remove_data` enqueues a `client.remove` job; `keep` or `stop` leaves retention to the seeding manager; private torrents default to `keep`;
4. if `opts.search` and redownload is allowed for the download's source, upsert one `SearchIntent{lane=redownload}` per target whose outcome is not `imported` or `not_wanted`; downloads from `interactive` grabs **MUST NOT** redownload unless the user enables it;
5. publish `download.failed{reason}`.
_Source: design/downloads.md §3.9.3; D20 (per-target redownload)._

**DLD-090** (MUST) A Blocklist row **MUST** record identity (`info_hash` for torrents; `(indexer_id, guid)` for Usenet and DDL; `(title, size)` as a fallback for both), protocol, typed reason, optional detail, the originating download, the scope (container and targets, for display) and `expires_at` (null = permanent). Evaluation **MUST** check the blocklist before accepting a release (`04-evaluation.md` EVL-058). Matching **MUST** be global by release identity, never per Title or container; the recorded scope is for display only. [OPN-110] _Source: design/downloads.md §3.4 Blocklist, I4; design/evaluation.md §3.15._

**DLD-091** (MUST) Blocklist entries **MUST** be permanent by default. Entries with reason `no_progress` for **public** torrents **MUST** expire after 30 days. Users **MUST** be able to set or clear expiry per entry and per reason. [OPN-016] _Source: design/downloads.md §6.2 Q10; open-issues C (Downloads)._

_Status, DLD-089–091._ Pack failures use the per-target redownload lane. `TestTVPackFailureQueuesOnlyWantedGains` checks native and encrypted failures, blocklisting, held targets, recurrence, manual grabs and replay. `TestSupersessionPackNotificationsAndFailure` checks redownload after a failed replacement. The worker permits automatic redownload for a manual pack only when it replaced a running download. Configuration failures are excluded and explicit policy actions retain their settings. `TestBlocklistIdentityAndExpiry` checks release identity and default and edited expiry.

**DLD-092** (MUST) The `redownload` lane **MUST** be dispatched at no more than R intents per minute globally (default 2), subject to indexer budgets. _Source: design/downloads.md §3.9.3._

**DLD-093** (MUST) Before dispatching a redownload intent for `(item, slot)`, the scheduler **MUST** count Downloads in phase `failed` with a target on that `(item, slot)` in a sliding window (default 24 h). If the count is ≥ 3, the intent **MUST** be dropped with outcome `dropped(recurrence)`, a `search.intent_dropped{recurrence}` alert **MUST** be raised, and that `(item, slot)` **MUST** be excluded from automatic search until the user acknowledges it or 7 days pass. The count **MUST** be a query over Download rows, not a separate counter. [OPN-012] _Source: design/downloads.md §3.9.3._

> **Status (DLD-094, DLD-104):** `POST /api/v1/downloads/{id}/fail|remove|ignore` (`activity:delete` on every library target; compare-and-swap on `version`; `409` for a finished download or while its import job runs) act on movie and TV Downloads. `fail` moves to `failed(user_failed)`, blocklists and searches only when asked (an explicit search applies to interactive grabs too), and applies the DLD-058 default disposition. `remove` moves to `abandoned(user_removed)`; `ignore` to `abandoned(user_ignored)`. A torrent is removed, or kept seeding, by the seeding manager; NZBFast items are deleted by the `client_cleanup` job (queue and history, by marker). Remaining gaps: manual import and archive passwords on `import_blocked`; retry exists for TV only; detaching an ignored torrent; a blackhole `.torrent` stays in the watch folder; a Download restored from a sanitized backup changes only its record.
>
> NZBFast removal after import or failure is on by default and turned off with `BONNYREAD_NZBFAST_REMOVE_COMPLETED=false` or `BONNYREAD_NZBFAST_REMOVE_FAILED=false` (environment settings, like the rest of the NZBFast client). Data of an imported download is deleted only after the library file is verified against the import journal; otherwise the item is removed with its data kept. A policy `client_disposition` of `keep` or `stop` leaves a failed item. An imported TV season pack is removed with its data, since every pack file is a private copy or reflink verified at record time. The delete calls (`mode=queue|history&name=delete&del_files=`) are tested against fixtures only, not a live NZBFast v1.11.0, and the managed-settings check does not yet require `delete_to_trash=false`, so NZBFast on macOS or Windows may move deleted data to the OS trash.

**DLD-094** (MUST) Users **MUST** be able to, on any non-terminal download: `fail(blocklist, search)`; `remove(delete_data)` (no blocklist, no search); `ignore` (`abandoned(user_ignored)`; the payload is left alone; a torrent stays with the seeding manager unless the user also detaches it); and on `import_blocked`: retry, manual import, supply an archive password. _Source: design/downloads.md §3.9.3 User actions; O17._

### 14. Seeding manager

**DLD-095** (MUST) The seeding manager **MUST** own every torrent Download once it leaves `downloading` (imported, failed-but-kept, not wanted, superseded-and-kept, and later racing downloads), and **MUST** be the only component that stops or removes them. It **MUST NOT** act while the phase is `extracting`, `processing` or `importing`. _Source: design/downloads.md §3.10; I3._

_Status._ `TestSupersessionMovieTorrents` checks that superseded private and privacy-unknown torrents stay with the seeding manager and that confirmed public torrents can be removed. `internal/domain/downloads/workflow/supersession.go` records the disposition without interrupting unrelated targets.

**DLD-096** (MUST) The seeding manager **MUST** maintain `DownloadLink` rows from library events, not from inode scans:
- on `file.imported` / `file.upgraded` with a `download_id` (`06-import.md` IMP-095): insert a link per new MediaFile with its transfer method, increment `library_refs`, and increment `hardlink_refs` for `hardlink` or `reflink` transfers;
- on `file.deleted` (any reason of `06-import.md` IMP-095: `upgrade`, `user_delete`, `manual_override`, `missing_from_disk`, `item_deleted`, `slot_removed`) or `file.moved` out of the library: delete the link and decrement the counts; when `library_refs` reaches 0, set `unlinked_at` and enqueue an immediate evaluation of that download.
With several slots (D20), each slot's file is its own link. _Source: design/downloads.md §3.10 Library links; D20._

**DLD-097** (MUST) `SeedingRule.unlinked_mode` **MUST** be `provenance` (default: no current library file came from this payload) or `hardlink` (no library file shares storage with the payload). In `hardlink` mode a library file moved to the recycle bin **MUST** continue to count as sharing storage until the recycle bin purges it (`recycle.purged`, `06-import.md` IMP-088). _Source: design/downloads.md §3.10._

**DLD-098** (MUST) For each owned download, the manager **MUST** evaluate, using the first enabled `SeedingRule` by priority whose scope matches (indexers, tracker domains, privacy, media kinds, clients, tags, phase `imported | failed | racing`):

```
met_oblig := obligation satisfied per obligation_mode (DLD-099), or tracker unregistered ≥ rule.unregistered_after
goal      := (rule.max_ratio set and ratio ≥ max_ratio and seeding_time ≥ rule.min_seed_seconds)
          or (rule.max_seed_seconds set and seeding_time ≥ max_seed_seconds)
          or (rule.max_inactive_seconds set and inactive ≥ max_inactive_seconds)
          or (unlinked(rule.unlinked_mode) and rule.when_unlinked ∈ {remove_now, remove_after_obligation})
guard     := rule.min_seeders set and seeders < min_seeders
act       := met_oblig and goal and not guard      // public torrents without an obligation have met_oblig = true
```

When `act` holds, the rule's action (`stop | remove | remove_data`) **MUST** be applied through a `client.*` job. A private torrent **MUST NOT** be removed before `met_oblig` unless the user forces it or the tracker has unregistered it. _Source: design/downloads.md §3.10 Evaluation; I6; O9, O14._

> **Status (DLD-096, DLD-097, DLD-098, DLD-100):** implemented for torrents. `GET`/`PUT /api/v1/settings/seeding-rules` stores the rules; the first enabled rule by priority whose scope matches (indexers, privacy, media kinds, clients, phases) applies, and with none the default acts once the obligation is met with the client's removal setting. Scope by tracker domain and tags is not implemented. DownloadLink rows are the catalog files that an import placed from the Download (`download_id` with `transfer`); they are created and deleted by library events, never by inode scans. `library_refs` and `hardlink_refs` are counted from them at each evaluation, and `unlinked_at` is set or cleared then. Link changes are picked up by the 5-minute evaluation, not by an immediate per-link job (DLD-105 gap). In `hardlink` mode, recycle-bin files do not yet keep counting until `recycle.purged`. `remove_data` is demoted while a hardlink or reflink link exists (unless the client allows removing linked data) and while another torrent in a complete `ListScope=All` listing has an overlapping content path (cross-seed). The action `stop` stops the torrent and hands it off (retention `stopped`). There is no web editor for the rules yet.

**DLD-099** (MUST) Seed obligations **MUST** support `obligation_mode ∈ {ratio_or_time, ratio_and_time, time_only}` per indexer, defaulting to `ratio_or_time`, populated from the indexer definition's minimum ratio and seed time (Cardigann `minimumratio` / `minimumseedtime`) where available. [OPN-011] _Source: design/downloads.md §3.10, §6.2 Q4; open-issues C (Downloads)._

**DLD-100** (MUST) `remove_data` **MUST** be demoted to `remove` (and the event **MUST** record why) if any of these hold:
- `hardlink_refs > 0`;
- the download has not finished import (`importing`, `import_blocked`, `processing` with client payload);
- any other torrent in the same client (listed with `ListScope=All`, cached per evaluation tick) has a content path overlapping the payload's paths (cross-seed).
_Source: design/downloads.md §3.10; I5._

**DLD-101** (MUST) While seeding, `unregistered_s ≥ rule.unregistered_after_seconds` (default 3600) **MUST** void the obligation. The resulting action **MUST** be `remove` when the payload is linked, and `remove_data` when unlinked and the rule allows it. `no_seeders` **MUST NOT** be evaluated while seeding. _Source: design/downloads.md §3.10 Dead and unregistered; O11; A10._

**DLD-102** (MUST) For a private torrent that reports `Unregistered` within its first minutes after add, the adapter's `Reannouncer` **MUST** be called every 7 s for up to 50 attempts; the `unregistered_s` clock **MUST** start only after that loop ends. _Source: design/downloads.md §3.10 (autobrr `run_transmission.go`, go-qbittorrent `ReannounceTorrentWithRetry`)._

> **Status (DLD-101, DLD-102):** implemented. `unregistered_after_seconds` comes from the matching seeding rule (DLD-098), or is 3600 when none matches. While downloading, a private torrent its tracker reports unregistered within 10 minutes of the grab is reannounced through the adapter's `Reannouncer` every 7 s for up to 50 attempts, driven by the persisted `reannounce_attempts`/`reannounced_at` and the observation poll. The policy `unregistered` clock is held at 0 until the loop ends. qBittorrent (`torrents/reannounce`), Transmission (`torrent-reannounce`), Deluge (`core.force_reannounce`) and rTorrent (`d.tracker_announce`) implement it; only the qBittorrent fake exercises it in tests. While seeding, the torrent's unregistered time voids the obligation after that time: the action is `remove_data` only when the payload is unlinked and the rule's action is `remove_data`, otherwise `remove`. No-seeders is not evaluated while seeding.

**DLD-103** (MAY) An opt-in client setting **MAY** push `max(obligation, rule)` seed limits to the client (`SeedLimitSetter`) as a safety net while bonnyread is down. It **MUST** be off by default. A client-side removal **MUST** surface as `retention=vanished`. [OPN-014] _Source: design/downloads.md §3.10, §6.2 Q7; open-issues C (Downloads)._

**DLD-104** (MUST) For Usenet, after import or failure the client history item **MUST** be removed per the client's `remove_completed` / `remove_failed` settings, and `retention` set to `removed`. For `client_done` payloads, data **MUST** be deleted only after the importer has moved or copied every placement. NZBFast deletes data after successful verified import by default (D41). _Source: design/downloads.md §3.10 Usenet and blackhole._

_Status._ If a claimed episode is skipped during pack import, the partial result retains the NZBFast data. Completed cleanup only queues when every claim is recorded and then verifies the destinations (`internal/kinds/tv/pack_completion.go`, `TestTVPackKeepsNonGainFiles`, `TestNZBFastPackCleanupVerifiesPlacements`). A missing or changed destination also preserves the source, as does disabling completed removal.

**DLD-105** (MUST) The seeding evaluation **MUST** run every 5 min for all owned downloads and immediately, as a single-download job, after a link change or a phase change. _Source: design/downloads.md §3.10._

### 15. Housekeeping

**DLD-106** (MUST) Hourly (default), housekeeping **MUST** treat top-level entries under each client's mapped download roots and each staging root as orphan candidates. An entry is claimed if it is the content path of any item in any client (`ListScope=All`), the staging or working path of a non-terminal download, or the output path of a download in `importing`, `processing` or `import_blocked`. Unclaimed entries older than `min_age` (default 24 h) **MUST** be moved to a quarantine directory (renamed on collision; copy then delete across devices), and quarantined entries older than `purge_after` (default 7 d) deleted. [OPN-012] _Source: design/downloads.md §3.11 step 1; O12._

Implementation (DLD-106; [#472](https://github.com/gpdl49/bonnyread/pull/472)): with NZBFast configured, only a directory in a Bonnyread category folder that is named exactly after a Download UUID can be quarantined. All of this must hold: the submission was acknowledged; the saved client and category match; the Download has ended and its data was meant to be deleted; an imported file is still verified in the library; and no client lists the item, including NZBFast's hidden history. The checks run again before the move to quarantine (same filesystem, after 24 h) and before the deletion (after 7 days). Everything else stays: data added by hand, unknown UUIDs, numbered copies, data kept on purpose, and Downloads without a saved client or with `download_client_target_changed`. An installation with only torrent clients keeps the wider rule above.

**DLD-107** (MUST) An orphan run **MUST** be skipped entirely if any client's snapshot is not complete. It **MUST** skip symlinks and honour exclude globs. Configuration validation **MUST** reject scan roots that overlap library roots. _Source: design/downloads.md §3.11._

Implementation (DLD-107): a run is also skipped when a client's listing or queue collapsed, or has no comparable predecessor after a restart. `bonnyread_download_orphan_skips_total` counts skipped runs by reason. `bonnyread_download_orphan_unidentified_entries` and `…_bytes` show, per category folder, the data that Bonnyread will not touch.

**DLD-108** (MUST) Staging directories of downloads in terminal phases, or with no Download row, **MUST** be deleted after 1 h. _Source: design/downloads.md §3.11 step 2._

Implementation (DLD-108): the daily housekeeping run removes staging directories that are inactive and unchanged for at least one hour, so removal can take up to a day longer than the hour above. When a staged file and a library file share storage, only the staging name is removed.

**DLD-109** (MUST) Download rows in a terminal phase with retention `removed`, `none` or `vanished` older than the history retention (default 365 d) **MUST** be deleted, with their `DownloadEvent` rows compacted into the shared history [OPN-203]. Blocklist rows **MUST** be kept until they expire or the user clears them. _Source: design/downloads.md §3.11 step 3._

Implementation (DLD-106–DLD-109): `internal/domain/downloads/housekeeping`, run hourly by the `system:downloads.orphans` schedule. The scan roots are the category directories Bonnyread's clients save into (`bonnyread-movies`, `bonnyread-tv` under the download root), not the whole root, so another application's data is never a candidate. Claims are the content paths of a torrent client's unfiltered listing, plus the directories and source paths of Downloads that are not terminal or whose payload a client still holds. Orphans move to `.bonnyread-quarantine` in the download root (`identified` inside it when NZBFast is configured), on the same filesystem, and `min_age`, `purge_after` and the excludes are fixed defaults. The run is skipped while a torrent client cannot list all of its items or NZBFast's queue and history cannot be read. A torrent blackhole configuration therefore never cleans, and neither does a node with no client or the first run after a restart (DLD-020). Staging cleanup is the `downloads.staging` task of the daily housekeeping run (04:15 UTC), not an hourly job. It removes the staging directory of a terminal or unknown Download once DLD-108's age is reached (`Staging.SweepAt`, `internal/domain/downloads/download_staging.go`). History retention only reports how many Downloads are past it; it deletes and compacts nothing until the shared history exists [OPN-203].

### 16. Search queue ("when to search")

**DLD-110** (MUST) All automatic and user-triggered "search for this item and slot" requests **MUST** be `SearchIntent` rows in one durable queue with lanes, unique on `dedupe_key = (item, slot, lane)`. How a search runs is owned by `03-acquisition.md`; this file decides what is searched and when. _Source: design/downloads.md §3.12._

**DLD-111** (MUST) Lanes and throttles:

| Lane | Source | Throttle |
|---|---|---|
| `user` | UI or API "search now" | indexer budget only |
| `redownload` | failure handler | DLD-092 and DLD-093 |
| `added` | item/slot newly monitored (search-on-add, requests, follows) | default 10 per minute |
| `backlog` | BacklogRules | trickle (DLD-117) |

Lanes **MUST** be served round-robin, with `user` first. Intents for several slots of the same item **MAY** be coalesced into one search; evaluation then selects per slot (`04-evaluation.md`). _Source: design/downloads.md §3.12._

**DLD-112** (MUST) Before dispatch the scheduler **MUST** ask acquisition `Budget.Available(indexer set, class=search)`. With no budget it **MUST** wait until the reported reset without consuming an attempt or raising an error. _Source: design/downloads.md §3.12 Rate; A3._

**DLD-113** (MUST) A BacklogRule's candidate set **MUST** be the `(item, slot)` pairs that are monitored, have no non-terminal Download targeting them, are past `post_release_grace` (default 6 h) since release or air date, are not excluded by DLD-093, and are `missing`, `cutoff_unmet` (quality), or `cf_below_cutoff` (stored file custom-format score below the profile's cutoff score; per file, never averaged over a series). _Source: design/downloads.md §3.12 Backlog rules._

_Status._ Single episodes can enter backlog search on unmet quality or custom-format cutoff through `internal/domain/library/wanted`. `TestTVEpisodeUpgrade` and `TestTVEpisodeUpgradeFormat` exercise the quality and format paths.

**DLD-114** (MUST) BacklogRules **MUST** filter candidates with Profilarr's filter DSL (nested AND/OR groups over library fields such as monitored, genres, tags, year, ratings, dates, status, release group, custom-format names, size), with fields generalised per media kind over the library entities of `02-domain-model.md`. The same evaluator **MUST** back the UI preview. _Source: design/downloads.md §3.12; profilarr upgrades filters._

**DLD-115** (MUST) Each rule **MUST** have a selector from at least `balanced_weighted` (default), `oldest_search_first`, `newest_first`, `lowest_score` and `random`. _Source: design/downloads.md §3.12 Selector._

**DLD-116** (MUST) `SearchLedger(item, slot)` **MUST** record `cycle_id`, `last_searched_at` and `last_outcome`. A pair **MUST** be eligible once per cycle; a new cycle **MUST** start only when the rule's pool is exhausted **and** `min_cycle` (default 7 d) has passed since the cycle began. Tags **MUST NOT** be written to represent cooldowns. _Source: design/downloads.md §3.12 Cycles instead of tags._

**DLD-117** (MUST) Each BacklogRule **MUST** have `interval` and `batch` (defaults 10 min, 1 pair), with deterministic jitter. The backlog lane **MUST** be skipped while the number of Downloads in `downloading` whose `no_progress_s = 0` is at or above `active_download_cap` (default 3). [OPN-012] _Source: design/downloads.md §3.12 Rate, Active cap._

**DLD-118** (MUST) A dispatched intent **MUST** carry a `search_id`; the completion signal for that `search_id` **MUST** set the intent's outcome directly, without polling. Acquisition's `SearchCompleted{search_id}` (`03-acquisition.md` ACQ-090) carries no grabs, because grabs are committed later by evaluation; which signal reports `grabbed []DownloadID` is open [OPN-209]. _Source: design/downloads.md §3.12 Observation._

Implementation (DLD-110, DLD-111, DLD-117): every lane is fed. "Search now" for a movie (`POST /api/v1/searches`) or a TV episode records a dispatched `user` intent carrying its `search_id`; `monitorMovie` with `searchOnAdd: true` queues an `added` intent (search-on-add is opt-in, DOM-073); a seeding redownload queues a `redownload` intent instead of starting a search. A movie search from the `backlog` lane spends the indexers' `backlog` budget class and rate lane; the other automatic lanes spend `automatic`. The dispatcher checks every class's budget before its transaction opens, since the rate limiter shares the SQLite store's single connection. A migration seeds the default rule `Wanted items` (missing, below cutoff, below custom-format cutoff; `balanced_weighted`, batch 1 every 10 min, cap 3), which replaces the retired 15-minute automatic movie search (`system:indexer.automatic` is deleted at boot; its job kind is a no-op for queued jobs). A queue-dispatched TV episode search grabs through the TV grab transaction (`autograbTVEpisode`, EVL-093) and reports its grabs as the intent outcome; a user's search leaves the choice to the user. Season packs are not queued.

### 17. HA placement

**DLD-119** (MUST) Download work **MUST** be placed per A1 (schedule rows claimed with `SKIP LOCKED` on every node, dedupe and concurrency keys for "at most one execution per subject"; no leader and no lease):

| Work | Mechanism |
|---|---|
| Client poll, observation ingest, clocks, transitions out of `downloading` | One per-entity schedule row per client (`dlclient.poll:<id>`), created and deleted with the client; job concurrency key `dlclient:<id>`, dedupe `WhilePendingOrRunning`, `high` priority. The job sets the row's `next_run_at` from the adaptive interval (DLD-035); hints set it to now and ring the scheduler doorbell. |
| Submit | Job on any node, idempotent by marker; concurrency key `download:<id>` |
| Client actions (remove, stop, label, skip files, reannounce) | Idempotent jobs on any node; "not found" is success |
| Extraction | `io`-queue job on any node; concurrency key `download:<id>` |
| Processing-hold timeout | A job scheduled at the deadline; the callback and the timeout both CAS on `version` |
| Import | `06-import.md` IMP-093 |
| DDL transfer (P3) | One long-running job per transfer with heartbeat; the reaper returns a dead node's job and another node resumes with `Range` |
| Seeding tick, housekeeping, blocklist and content-list refresh, qBittorrent glob push | System schedule rows with dedupe `WhilePendingOrRunning` |
| Backlog dispatch | One schedule row per BacklogRule, plus the lane dispatcher job (dedupe `WhilePendingOrRunning`) |
| Push-hint endpoint, queue API, SSE | Any API node |

_Source: A1; D20 (D14 amended); design/downloads.md §3.13; design/runtime.md §3.4–§3.5._

**DLD-120** (MUST) A poll job reclaimed after a node failure **MUST** resume from the persisted observation and clocks; the Δ cap in DLD-051 **MUST** prevent the failover gap from counting. Every write caused by a job **MUST** be fenced by the job's `(id, attempt)` (`12-platform.md`). _Source: design/downloads.md §3.13; design/runtime.md N1._

**DLD-121** (MUST) LISTEN/NOTIFY **MUST** be used only to wake the scheduler and invalidate UI state; correctness **MUST NOT** depend on a notification being delivered. _Source: A4._

### 18. Events and metrics

**DLD-122** (MUST) The download lifecycle **MUST** publish these events through the outbox (`12-platform.md`): `download.grabbed`, `download.progress` (throttled, SSE only), `download.attention{condition}`, `download.failed{reason}`, `download.extraction_started`, `download.extraction_completed`, `download.extraction_failed`, `download.processing_requested`, `download.processing_timed_out`, `download.manual_interaction_required`, `download.imported`, `download.seeding_stopped`, `download.removed{data_deleted}`, `download.unlinked`, `download.unregistered`, `download.orphan_quarantined`, `search.intent_dropped{recurrence}`. Every payload **MUST** include the targets as `(item, slot)` pairs. _Source: design/downloads.md §3.14; D7._

_Status (2026-12-27), DLD-122:_ partly implemented. Not published: `download.extraction_started`, `download.extraction_completed`, `download.seeding_stopped`, `download.removed`, `download.unlinked`, `download.unregistered` and `download.orphan_quarantined`. `search.intent_dropped` goes to the `activity` topic only, not to notifications. Packs publish grab and manual-interaction notices and a consolidated `file.imported` event for the recorded episodes. `TestSupersessionPackNotificationsAndFailure`, `TestTVPackBlockNotificationRetry` and `TestTVPackRefreshesRecordedEpisodes` cover those paths. Packs use `file.imported` for their completion notification and refresh.

**DLD-123** (MUST) Prometheus metrics **MUST** include: downloads by phase and retention; policy firings by condition and action; time in phase (histograms); extraction bytes and duration; processing-hold duration and outcome; poll latency and errors per client; seeding ratio distribution; orphan bytes quarantined; searches per lane, grabs per search and upgrades per cycle. _Source: design/downloads.md §3.14, §3.12; D7; A9._

## Data model

Shared entities (`Item`, `SlotDefinition`, `TitleSlot`, `ItemSlot`, `MediaFile`, `Tag`) are owned by `02-domain-model.md`, `Indexer` by `03-acquisition.md` and `User` by `10-identity-and-access.md`. `Download`, `DownloadTarget` and `Blocklist` are owned by this file (as `02-domain-model.md` §3.3 states); a Download has no single slot column (DLD-047).

```go
DownloadClient {
  name string unique; kind enum(qbittorrent, transmission, deluge, rtorrent, nzbfast,
                                blackhole_torrent, aria2, flood, ddl)
  protocol enum(torrent, usenet, ddl); enabled bool; priority int default 1
  settings json            // host, credentials (secret fields), base category, per-kind categories, remove_completed/remove_failed
  labels json              // which lifecycle labels to mirror
  extraction enum(auto, always, never) default auto
  poll_fast_s, poll_slow_s, poll_seeding_s int?
  round_robin json         // DB cursor per priority group
  glob_push_hash string?
  edges: path_mappings -> RemotePathMapping; tags M2M Tag; schedule -> Schedule (dlclient.poll:<id>)
}
RemotePathMapping { client -> DownloadClient; remote_prefix, local_prefix string; unique(client_id, remote_prefix) }

Download {
  id uuid
  client -> DownloadClient; client_ref string?; marker string
  protocol enum; kind enum(library, racing)                  // racing: later phase, no targets
  // release snapshot, immutable after grab
  indexer -> Indexer?; guid, title string; size int64; info_hash string?; private bool
  indexer_flags json; release_digest json                    // parsed quality + CF digest from evaluation
  source enum(rss, search, interactive, irc, backlog, redownload, user_push)
  seed_obligation json      // {mode, min_ratio, min_seconds}
  grabbed_by -> User?; grabbed_at time
  // phase axis
  phase enum(submitting, downloading, extracting, processing, importing, import_blocked, imported, failed, abandoned)
  phase_at time; version int; reason enum?; reason_detail string?
  // retention axis
  retention enum(none, active, seeding, stopped, removed, vanished); retention_at time; data_deleted bool
  stopped_by_policy bool; library_refs int; hardlink_refs int; unlinked_at time?
  // latest observation
  obs json; observed_at time?; output_path string?
  // clocks (seconds accumulated while observable)
  no_progress_s int; progress_mark_bytes int64; metadata_s, slow_s, slow_eta_s, unregistered_s, no_seeders_s, inactive_s int
  absent_polls int
  // extraction, processing, import
  extract_state enum(pending, running, done, failed)?; staging_path string?
  processing_rule -> ProcessingRule?; processing_deadline time?
  extract_attempts, import_attempts int; next_attempt_at time?
  blocked_since time?; attention_notified bool; overrides []string
  edges: targets -> DownloadTarget; files -> DownloadFile; links -> DownloadLink; events -> DownloadEvent
  index: unique(client_id, client_ref); (info_hash); (phase); (retention)
}
DownloadTarget {
  download -> Download; item -> Item; slot -> SlotDefinition
  outcome enum(pending, imported, not_wanted, rejected, skipped, superseded); reason string?; media_file -> MediaFile?
  unique(download_id, item_id, slot_id); index(item_id, slot_id, outcome)
}
DownloadFile { download -> Download; idx int; path string; size int64
               verdict enum(allow, skip, deny); class enum(media, extra, archive, sample, executable, dangerous, other)
               processing_result enum(pending, ready, failed)? }
DownloadLink { download -> Download; media_file -> MediaFile; source_rel_path string
               kind enum(hardlink, reflink, copy, move); created_at time; unique(download_id, media_file_id) }
DownloadEvent { download -> Download; at time; type string; reason string?; detail string?
                actor enum(system, user) + user -> User?; data json }

Blocklist {
  info_hash string?; indexer -> Indexer?; guid string?; title string; size int64?; protocol enum
  reason enum; detail string?; download -> Download?; scope json   // container + targets, display
  created_at time; expires_at time?                                 // null = permanent
  index: (info_hash); (indexer_id, guid); (title, size)
}

DownloadPolicy { name; enabled; priority int
  condition enum(no_progress, metadata, slow_speed, slow_eta, unregistered, no_seeders, max_age, import_blocked, extract_failed)
  scope json      // protocols, privacy, indexer_ids, client_ids, tags, media_kinds, completion_min/max, min/max_size
  after_seconds int; params json   // min_progress_bytes, min_speed, window_seconds, max_eta, ignore_when_alt_speed, reason_class
  action enum(fail, notify, stop, relabel); action_params json  // blocklist, search, client_disposition, label
  simulate bool }
ImportReasonPolicy { reason_class enum(content_blocked, permanent, overridable, transient, needs_user, not_wanted, partial)
  code string?    // override for one code
  action enum(fail, accept, retry, wait_user, complete_without_import)
  max_attempts int?; fail_after_seconds int?; accept_partial_after_seconds int? }
FileContentPolicy { media_kind enum; mode enum(denylist, allowlist); rules json; source_url string?; refresh_seconds int
  on_blocked enum(skip_files, fail_if_all, fail_if_any); push_to_client bool default false }
ProcessingRule { name; enabled; priority int; scope json   // media_kinds, slot_ids, tags, indexer_ids, client_ids, protocols
  timeout_seconds int default 21600
  on_timeout enum(import_blocked, fail, import_unprocessed) default import_blocked
  on_failed enum(import_blocked, fail) default import_blocked }
SeedingRule { name; priority; enabled
  scope json      // indexer_ids, tracker_domains, privacy, media_kinds, client_ids, tags, phases
  max_ratio float?; min_seed_seconds, max_seed_seconds, max_inactive_seconds, min_seeders int?
  when_unlinked enum(ignore, remove_after_obligation, remove_now); unlinked_mode enum(provenance, hardlink)
  unregistered_after_seconds int default 3600; action enum(stop, remove, remove_data) }

BacklogRule { name; enabled; filter json (DSL); selector enum; batch int; interval_s int; min_cycle_s int
  post_release_grace_s int; active_download_cap int; schedule -> Schedule }
SearchIntent { item -> Item; slot -> SlotDefinition; lane enum(user, redownload, added, backlog); reason string
  not_before time?; dedupe_key string unique; created_by -> User?
  state enum(queued, dispatched, done, dropped); search_id ulid?;   // 03-acquisition.md Release.search_id outcome json }
SearchLedger { item -> Item; slot -> SlotDefinition; cycle_id int; last_searched_at time; last_outcome string
  unique(item_id, slot_id) }
```

## Flows

### F1. Public torrent stalls at 40%

1. Evaluation reserves a grab for `(S02E05, slot hd)`. In the same transaction: `Download{phase=submitting}`, one target, a `download.submit` job (DLD-008).
2. The submit job fetches the `.torrent`, stores hash H as marker, passes the content check, selects qBittorrent, calls `Add` (category `bonnyread-tv`), CASes to `downloading`, `retention=active`, and pokes the client's poll schedule.
3. The poll job (fast interval) sees growth ≥ 50 MB per poll, so `no_progress_s` stays 0. The swarm dies at 4 GB; each poll adds Δ.
4. The NAS reboots for 20 min: the client is `degraded`, Δ = 0 (DLD-053). The user pauses overnight: clocks freeze.
5. `no_progress_s` reaches 6 h; the evaluator returns `fail{blocklist, search, remove_data}`.
6. The failure handler, in one transaction: CAS to `failed(no_progress)`; Blocklist `{info_hash=H, expires_at=+30 d}`; `client.remove(H, deleteData)` job; `SearchIntent{redownload, S02E05, hd}`; `download.failed`.
7. The redownload dispatcher checks the recurrence guard (1 failure in 24 h), the rate and the budget, then dispatches. Evaluation rejects H by the blocklist and grabs the next-best release.

*Failure path (private):* threshold 24 h, disposition `keep`; the item stays in the client with `phase=failed` and the seeding manager owns it.

### F2. One release, two slots, RAR'd torrent (D20)

1. Evaluation selects `Movie.2023.2160p.UHD.BluRay.REMUX-GRP` for slots `uhd` and `best` of movie M, and commits one grab with targets `{(M, uhd), (M, best)}` (DLD-010).
2. The submit job adds one torrent. Completion settles; `FindCompressedFiles` finds `movie.rar`; CAS to `extracting`; retention becomes `seeding`.
3. The extract job wipes staging, checks space, extracts into `<uuid>.partial/`, renames to `<uuid>/`, and CASes to `importing` (no processing rule matches).
4. The import job receives `ImportRequest{targets=[(M,uhd),(M,best)], payload=owned}`. The importer places a reflink (or, if unsupported, a copy) into the `best` root and moves the staged file into the `uhd` root (`06-import.md` IMP-052). Two MediaFiles, two `file.imported` events.
5. The seeding manager inserts two DownloadLinks (`reflink`, `move`): `library_refs=2`, `hardlink_refs=1` if the reflink was used. Both targets `imported`; CAS to `imported`.
6. Later, slot `best` is upgraded: one link is deleted, `library_refs=1`; slot `uhd` is unaffected (DLD-050).

*Failure path:* the probe shows the file is 1080p mislabelled. `uhd` rejects with `NoSlotAccepts`, `best` imports. The outcome is partial: `import_blocked(partial)` and a notification (DLD-087).

### F3. External processing hold

1. A ProcessingRule "remux movies" matches movie downloads. An NZBFast download reaches settled completion; no extraction is needed.
2. CAS `downloading → processing`. The media file is reflinked (or copied) into `<staging>/<uuid>/`; `download.processing_requested` is published with the working directory and a deadline of +6 h.
3. The user's tool remuxes `movie.mkv` in place and calls `POST /api/v1/downloads/{id}/processing {result: ready}`.
4. CAS `processing → importing`; the importer discovers the working directory afresh and moves the file (payload `owned`).

*Failure paths:* the tool reports `failed` → `import_blocked(processing_failed)` + notify; no callback by the deadline → `import_blocked(processing_timeout)` + notify; a callback after the download left `processing` → `409`.

### F4. Private torrent unlinked by an upgrade

1. The torrent is imported by hardlink: `library_refs=1`, `hardlink_refs=1`; obligation ratio 1.0 or 72 h.
2. On day 2 an upgrade retires the file; `file.upgraded` removes the link: `library_refs=0`, `hardlink_refs=0`, `unlinked_at=now`; an evaluation runs: obligation not met, nothing happens.
3. At 72 h the obligation is met, the unlinked goal holds, the swarm guard passes; action `remove_data`. The cross-seed check finds another torrent sharing the content path, so the action is demoted to `remove` (DLD-100).

### F5. Usenet import rejected for a typed reason

1. NZBFast unpacks; the adapter confirms settled completion; `payload=client_done`; import job.
2. The importer returns request-scope `NoMediaFiles` (only a 2 MB sample) and file-scope `ExecutableFile`.
3. Reason class `content_blocked` → fail + blocklist `(indexer, guid)` + `client.remove(deleteData)` + redownload intent. Nothing matches message text.

*Variants:* `SampleIndeterminate` → overridable → re-import with override; `AmbiguousMatch` → `import_blocked` + one notification; `MinimumFreeSpace` → backoff in `importing`, after 24 h `import_blocked(transient_exhausted)`.

## Non-goals

| Non-goal | Reason |
|---|---|
| Unpackerr's standalone watch-folder extraction (folders not tied to a download) | No library outcome; the extraction pool could serve it later as an optional feature. [OPN-013] |
| Strikes, strike decay and connectivity gates | Replaced by condition clocks with Δ = 0 while degraded (D19). |
| Client categories as a state machine (`cleanuparr-unlinked` etc.) | State is in the database; labels are cosmetic mirrors only. |
| Inode link-count scans to detect unlinked torrents | Replaced by library events and `DownloadLink`. |
| Title-keyed tracking, "left the queue ⇒ imported", delete delays | The Download row and the staging root make them unnecessary. |
| Force-import via text matching of status messages | Replaced by typed reason classes and the `overridable` class. |
| `DownloadedEpisodesScan` and other compatibility endpoints | D7. |
| Removing only when the client paused at ratio | The seeding manager decides for every client. |
| One slot per download (grab the same release twice) | Superseded by D20. |
| Window-based obligations ("seed X h within Y days") | Not expressible by current indexer definitions; may be added as an `obligation_mode` later. |

## Traceability

| Reference | Preserved | Changed deliberately (D19) |
|---|---|---|
| Sonarr/Radarr/Lidarr/Bookshelf download handling | Queue with progress and targets (O1); auto-import (O2); visible block with one notification (O3); client failure → fail + blocklist + redownload (O4); client selection by protocol, tags, priority (O15); remote path mappings (O16); manual fail/remove/ignore (O17); blackhole (O19); `checkingUP` not complete | Durable Download row keyed by marker instead of in-memory tracked downloads rebuilt by title parsing; typed reasons instead of status strings; authoritative grab targets; multi-slot downloads (D20); throttled redownload with recurrence guard |
| Cleanuparr | Stall, metadata, slow rules; malware/content lists (importable format); failed-import handling; seeding rules; unlinked, dead and unregistered detection; orphan quarantine; simulate mode; private-tracker protections; collapsed-list guard | Condition clocks instead of strikes; one policy table with capabilities instead of per-client tables; in-process reason policy instead of text matching and force-import round trips; event-driven links instead of inode scans |
| Unpackerr | Multi-volume RAR/7z/zip extraction via xtractr with passwords and limits; seeding archives untouched | Staging root on the library filesystem, importer moves the output; no delete delay, title map or history restore; watch-folder mode dropped |
| autobrr | go-* client libraries; reannounce loop for unregistered private torrents | — |
| Kapowarr | DDL queue with host quota handling (P3) | Quota pauses queued work instead of dropping it; hosts resolve, core streams (A11) |
| Profilarr upgrades | Filter DSL, selectors, round-robin | Cycles in `SearchLedger` instead of cooldown tags |
| Prowlarr | Per-indexer seed ratio, seed time, pack seed time | Captured at grab into the Download |
