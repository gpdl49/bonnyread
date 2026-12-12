# NZBFast review: Lidarr, Bookshelf and Whisparr (v2 and Eros)

> Review note (2026-09-29), one of four inputs to [design/nzbfast-integration.md](../../design/nzbfast-integration.md). The background notes it cites (`api.md`, `engine.md`, `platform.md`) were working notes; where they differ, [analysis/nzbfast.md](../nzbfast.md) is authoritative. Claims found to contradict that analysis or the NZBFast source are marked **[Corrected]** inline. Recommendations here are inputs, not decisions; the design doc records which were adopted.

Scope: `submodules/{lidarr,bookshelf,whisparr,whisparr-eros}`, compared against `submodules/{sonarr,radarr}`, with NZBFast behaviour read from `submodules/nzbfast` @ 370da77. I worked offline. Paths are relative to each repo's `src/NzbDrone.Core/` for the *arrs and to `crates/` for NZBFast. **(inf)** marks an inference, not something the code states. The Sonarr/Radarr baseline is covered elsewhere, so this file lists only the places where these four apps differ from it, plus the media-type needs that NZBFast handles differently.

Lineage matters here:
- Whisparr v2 is a Sonarr fork (scenes are modelled as episodes of a site "series").
- Whisparr-Eros (v3) is a Radarr fork (scenes and movies are modelled as movies).
- Lidarr is an older Sonarr-v3-era fork with a tag-driven importer.
- Bookshelf is a Readarr revival, forked from Lidarr, and inherits Lidarr's importer.

---

## 0. Top findings

1. **NZBFast's smart dupe key does not know media type and ignores category. It will hold music and book upgrades.** For a name like `Artist - Album (2020) [MP3]` the year arm produces the key `artist album/2020` (`nzbfast-daemon/src/job_dupe.rs:156-190`). The same key comes from `... [FLAC]`, from an ebook `Author - Title (2019) (epub)` and from the audiobook of that book. The check scans the queue and Completed history with no category filter (`nzbfast-daemon/src/dupe.rs:95-130`). The effect: an MP3→FLAC upgrade, or an ebook then an audiobook, is parked as `DUPLICATE`, paused at priority -3. Readarr/Bookshelf users escape this today only by running two instances against two SABs. bonnyread does both formats in one process, so it must send `nzbname=<uuid>` (a UUID has no smart key) or set `dupe_scope=exact`.
2. **NZBFast classifies by the job *name*, not by category, and several of its passes act on that classification.**
   - Music and books map to base `None`, so no sweep and no rename (`nzbkit-base/src/categories.rs:490-497`).
   - Detecting music or a book needs a format marker and no video evidence (`nzbkit-base/src/release.rs:1388-1466`).
   - `Artist - Album (2020)` without a format token, or the documented miss `Adele-30-2021-C4`, falls through to **Movie** (`release.rs` `scene_media` doc). Movie-base jobs get `rename_junk`, which deletes `txt`, `nfo`, `md5` and `sfv` (`nzbfast-unpack/src/smart.rs:264-267`). With `auto_rename` on they also get the folder move to `Title (Year)` (`nzbfast-daemon/src/naming.rs:665`).
   - Adult scene names carry a resolution, so they are Movie or Tv (daily) and get the same passes.
   - Remedy: `nzbname=<uuid>` together with `auto_rename=false`, `rename_junk=false`, `rename_media_only=false`, `identity_lookup=false`. These are global switches; there is no per-category rename toggle (`nzbfast-daemon/src/settings.rs:593-646`, and `cat_meta` only overrides `nzb_name`).
3. **With `auto_rename=false`, NZBFast never names or adds an extension to an obfuscated audio or video file.**
   - The only audio namer, `rename_obfuscated_audio` (it names from tags and adds the sniffed extension), runs only inside the `auto_rename` arm (`naming.rs:657-700`).
   - The extension sniffer for extensionless video (`smart/videoext.rs:152`, `pub(super)`) likewise runs only via `rename_obfuscated_video`.
   - PAR2/SFV/yEnc deobfuscation at settle is always on, so the common case is fine.
   - A fully obfuscated post without PAR2 names therefore lands as extensionless hashes, and every one of these importers filters by extension, so it imports nothing. **Gap.** bonnyread's importer must content-sniff extensionless files (FLAC, ID3/MP3, MP4/M4B, Ogg, EPUB `mimetype`, PDF, MKV/MP4). Alternatively, NZBFast upstream could split out an "obfuscated-name repair only" switch.
4. **Multi-disc and tree layouts survive in current NZBFast.** Safe archive member paths and PAR2 FileDesc paths keep their directories, which is the relpath-preserve ruling of 29 Aug 2026 (`nzbkit-base/src/disk/relpath.rs` header; `nzbkit/src/extract/deliver.rs:45-52`; test `safe_member_paths_land_as_a_tree`). So `Album/CD1/01.flac` and `Album/CD2/01.flac` arrive as a tree, which Lidarr's `CD`/`Disc` folder grouping needs (`MediaFiles/TrackImport/Identification/TrackGroupingService.cs:22-25,173-240`).
   - Pin bonnyread's supported NZBFast to a build that includes this ruling (1.7.1 does, since it is dated 2026-09-26).
   - Caveat: `rename_obfuscated_audio` reads only the top level (`nzbfast-unpack/src/smart/audioname.rs:53-66`, non-recursive `read_dir`). That is moot when `auto_rename` is off.
5. **Hazard: an obfuscated, extensionless EPUB/CBZ/DOCX may be unzipped. (inf)**
   - Zip-shaped deliverables are protected by extension only (`nzbkit-base/src/zip.rs:78-81` `FINAL_FILE_EXTS`; `.cbr/.cb7` in `nzbkit-base/src/names.rs:106`).
   - The content-side `mimetype` (EPUB) marker check exists only for *stubbed* archives with `base != 0` (`zip.rs:517-594` `stubbed_archive`).
   - A bare zip wearing a hash name is collected "obfuscated by magic" (`zip.rs` `Shape::Single` doc).
   - If PAR2 does not restore the `.epub` name first, the book is extracted into its XHTML parts. Needs a repro test, then either an upstream fix (apply `FINAL_CONTENT_MARKERS` to offset-0 zips) or bonnyread detecting an EPUB-shaped tree (`mimetype` + `META-INF/container.xml`) as failed.
6. **Audiobook part order comes from filenames.** Bookshelf numbers parts by natural filename order when tags carry no part numbers (`MediaFiles/BookImport/ImportApprovedBooks.cs:133-141`). So hash-named MP3 audiobooks import in random order. NZBFast's PAR2 rename fixes the common case; the tag-based namer (only under `auto_rename`) would prefix `NN - `. bonnyread should order parts by tag track/disc number first, and use filenames only as a fallback.
7. **NZBFast downloads one job at a time** (`nzbfast-daemon/src/daemon.rs:2676` `pick_job`: priority, then FIFO). In a monolith, a 60 GB remux ahead of forty 30 MB ebooks and albums blocks them all. None of the four apps has to care about this today, because each runs its own SAB category queue. bonnyread should set per-media-type priority (below) and never use Force (2), which also bypasses pause and quota.

---

## 1. Which download clients each app supports

The Usenet sets are identical across all six apps (Sonarr and Radarr included):

| Client | Sonarr | Radarr | Lidarr | Bookshelf | Whisparr v2 | Eros |
|---|---|---|---|---|---|---|
| SABnzbd, NZBGet, NzbVortex, Pneumatic, UsenetBlackhole, UsenetDownloadStation | yes | yes | yes | yes | yes | yes |

- Torrent-side differences only: RQBit and Tribler exist in Sonarr and Whisparr v2 but not in Lidarr, Bookshelf or Eros. Freebox is missing in Bookshelf.
- Nothing is media-specific, so dropping every non-NZBFast Usenet client costs these four apps nothing unique.
- Lidarr's NZBGet `_deleteFailedStatus` lacks `"BAD"` (`Download/Clients/Nzbget/Nzbget.cs:24`). This is moot.

SABnzbd adapter drift from Sonarr v4 matters only because it shows which checks each app relies on:

| App | Default SAB category | Sorting checks | Notes |
|---|---|---|---|
| Lidarr | `music` (`Download/Clients/Sabnzbd/SabnzbdSettings.cs:43`) | Only the legacy `enable_*_sorting` flags. No SAB ≥4.1 `Sorters` check (`Sabnzbd.cs:265,478`; `SabnzbdFullStatus` has no `Sorters`) | Settings class is not `DownloadClientSettingsBase` |
| Bookshelf | `Readarr`, capital R (`SabnzbdSettings.cs:43`) | Same as Lidarr | `GetStatus` never sets `SortingMode` |
| Whisparr v2 | `tv` (`SabnzbdSettings.cs:42`) | Sonarr-identical | Collides with Sonarr's default folder. NZBFast documents this as a fork artefact (`nzbfast-daemon/src/daemon_cats.rs:73-110`) |
| Eros | `whisparr` (`SabnzbdSettings.cs:42`) | Adds the `Sorters` check (`Sabnzbd.cs:548-557`) | Otherwise Radarr-identical |

NZBFast pre-registers `* tv movies music books`. The `Readarr` and `whisparr` categories fail an *arr connection test out of the box (`daemon_cats.rs:73-110`); any category auto-registers on first add. NZBFast's equivalent of SAB sorting is **Smart Folders** (`tv_sort`) plus the rename passes, and `get_config` reports `sorters: []` and `enable_tv_sorting: 0` whatever those are set to. So no SAB-style sorting check can see them.
- **Recommendation:** bonnyread's health check must read `nzbfast.smart_folders`, `auto_rename`, `rename_*`, `move_completed(_cats)` and `write_through(_cats)` from `get_config`. It should fail loudly if any of them is set for a bonnyread category.

---

## 2. Lidarr (music)

| # | Lidarr behaviour (file:line) | Why | NZBFast behaviour for music | bonnyread recommendation |
|---|---|---|---|---|
| L1 | **Tag-first identification.** It reads tags for every file (`MediaFiles/TrackImport/ImportDecisionMaker.cs:79-120`, `AudioTagService.ReadTags`), then groups tracks into releases by folder, then by album tag, then by artist+album tag (`TrackGroupingService.cs:28-73`). The download title and folder name are only hints (`DownloadClientAlbumInfo`, `FolderAlbumInfo`) | Scene and P2P music naming is inconsistent. Tags plus MusicBrainz distance are more reliable | Deobfuscation (PAR2 FileDesc, SFV, yEnc names) restores real names at settle. The tag-based namer exists but only under `auto_rename` (`naming.rs:694`; `smart/audioname.rs`). Music is base `None`, so no sweep and no rename when the name classifies as Music | Keep tag-first identification. Filenames matter only for untagged files. Force `auto_rename=false`. Content-sniff extensionless files (finding 3) |
| L2 | **Multi-disc folders** (`CD1`, `Disc 2`) are merged into one release (`TrackGroupingService.cs:22-25,173-240`) | Box sets are posted as per-disc folders | Tree-preserving extraction and PAR2 paths since 2026-08-29 (finding 4). The disk ladder has preserved trees for longer (`rarfix::sanitized_entry_path`, per the relpath header). When a path is refused (more than max depth, or unsafe), it flattens and disambiguates names (`extract/deliver.rs:52` `claim_name`) | Require an NZBFast build with relpath-preserve. Handle a flattened `01.flac`/`01 (2).flac` by grouping on disc-number tags, as Lidarr already does |
| L3 | **Audio-only extension allowlist**: mp2 mp3 m4a m4b m4p ogg oga opus wma wav wv flac ape aif aiff aifc (`MediaFiles/MediaFileExtensions.cs:13-31`). There is **no `.cue`, `.dsf`/`.dff`, `.mka`** | | NZBFast keeps `cue`, `log`, `m3u` and `jpg` (not in `JUNK_EXTS`). Its `PAYLOAD_EXTS` protects audio, `cue` and `log` even under `rename_media_only` (`smart.rs:241-257`). It never splits a cue+single-FLAC image | **Media-type need NZBFast does not cover:** a CUE+FLAC image imports as one "track" and fails Lidarr's track-count checks. bonnyread either splits CUE images at import or rejects them at the decision stage using the NZB file list before grab. **[Corrected]** Not via `get_files`: it answers only queued jobs (a history row returns `unknown nzo_id`, `nzbfast-api/src/api/queue/files.rs`), and before the grab no job exists. Use bonnyread's own parse of the fetched NZB's file subjects |
| L4 | **Partial album becomes terminal `ImportFailed`**, not ImportBlocked: `CompletedDownloadService.cs:159-180` sets ImportFailed and publishes `AlbumImportIncompleteEvent`. The state survives restart through the `DownloadImportIncomplete` download-history event (`TrackedDownloads/TrackedDownloadService.cs:143,252`). Sonarr instead re-blocks and retries | An album missing tracks will not fix itself, so Lidarr stops retrying | NZBFast fails the whole job if data is missing beyond repair (`*.nzbfast-partial` quarantine), so "partial" really means the release itself lacked tracks | Adopt Lidarr's terminal "import incomplete" state, persisted per `nzo_id`. Offer "blocklist and search again" instead of re-polling |
| L5 | **"All imported" is counted in tracks, not files**: imported tracks must be at least the sum of `TrackCount` over monitored releases (`CompletedDownloadService.cs:192-196`) | An album is N tracks, not one file | – | Completion is per track. Multi-disc counts all discs |
| L6 | **Folder cleanup**: after a move-import it deletes the source folder unless an audio file remains or a `.rar` over 10 MB remains (`DownloadedTracksImportService.cs:114-155`). An empty result checks for executables or archives (`:355-370`) | Many small leftovers (cover art, logs) | Arr-origin Completed rows are **not** flipped to Failed when the folder vanishes (`nzbfast-daemon/src/history.rs:862-890`). bonnyread's `bonnyread/x` User-Agent is recorded as `arr:bonnyread` | bonnyread deletes the job folder itself after import, or calls `mode=history&name=delete&del_files=1`. It should keep `.nzbfast.manifest` out of the "leftover" test |
| L7 | **No `RejectedImportService`** (Sonarr v4's "fail download on dangerous or executable file") and no ManualInteractionRequired event (compare the Sonarr `Download/` listing) | Older fork | NZBFast's indexer-side junk scorer flags an `.exe` riding a media release (`nzbkit-base/src/junk.rs:190-196`), but that is index-only | Apply Sonarr v4's dangerous-file policy to every media type in bonnyread |
| L8 | **Artist lookup parses the download title** (`CompletedDownloadService.cs:85`) and falls back to grab history | SAB job name = release title | With `nzbname=<uuid>` the title means nothing | bonnyread resolves by `nzo_id` → grab record and never parses the client-side title |
| L9 | Priority: albums released in the last 14 days are "recent" (`Parser/Model/RemoteAlbum.cs:28-31`, `Sabnzbd.cs:43`) | | Priorities are SAB ints; `cat_meta.priority` supplies a per-category default (`daemon_cats.rs`) | Default music to High (1). Albums are small, so they clear the single download lane quickly |
| L10 | Dupe: Lidarr's upgrade grabs send a new release of the same album | | Smart dupe key `artist album/year` holds the upgrade (finding 1) | `nzbname=<uuid>` (or `dupe_scope=exact`). Handle `held` in the `addfile` response as an error |

Small-file volume: albums are 10-40 plain files, often each with its own PAR2 set, plus cover, log and cue. NZBFast gives metadata files a bounded "metatail" wait (`nzbfast-engine/src/get/workers/metatail.rs`). Its census forgives a missing PAR2-uncovered file only if the extension is in `JUNK_EXTS` (`smart.rs:271-278`). So a missing uncovered `.jpg`, `.cue` or `.log` can fail an otherwise whole album **(inf)**. If bonnyread sees `fail_kind=missing` on music, it should inspect which files were missing before blocklisting. **[Corrected]** `get_files` cannot do this: a failed job is a history row, and `get_files` answers only queue rows. Compare the cached NZB (or `/jobnzb/<nzo_id>`) with what landed on disk instead.

---

## 3. Bookshelf (Readarr revival: ebooks and audiobooks)

| # | Bookshelf behaviour (file:line) | Why | NZBFast behaviour | bonnyread recommendation |
|---|---|---|---|---|
| B1 | **One format per instance.** The README says an ebook and an audiobook of the same book need two instances (`bookshelf/README.md`). Import scans every text and audio extension regardless of profile (`MediaFiles/DiskScanService.cs:249-279`, `MediaFileExtensions.cs:13-40`) | Book and Edition model limits | Dupe key `author title/year` is identical for the epub and the m4b posts, with no category scoping (finding 1) | bonnyread models the format per wanted item. Use two NZBFast categories, `bonnyread-ebook` and `bonnyread-audiobook` (separate folders). Always `nzbname=<uuid>` |
| B2 | **Extension allowlists.** Text: epub kepub mobi azw3 pdf. Audio: flac ape wavpack wav alac mp2 mp3 wma m4a m4p m4b aac mp4a ogg oga vorbis (`MediaFileExtensions.cs:13-40`). **No** cbz/cbr, azw, fb2, djvu, txt, rtf or opus | | NZBFast keeps these formats out of every sweep for base None. Under Movie misclassification, `txt` is in `JUNK_EXTS` (`smart.rs:265`). The "all would be deleted" guard (`smart.rs:~2040`) saves a job made only of `txt`+`nfo`, but not `book.txt` next to `cover.jpg` **(inf)** | Force `rename_junk=false` (and `nzbname=<uuid>` so the job never classifies as Movie). bonnyread's allowlist should add `azw`, `fb2`, `cbz`/`cbr` (if comics are in scope) and `opus` |
| B3 | **Text files are always single-file releases.** Audio is grouped by folder, then book tag, then author+book (`BookImport/Identification/TrackGroupingService.cs:28-75`), with the same multi-disc/part folder regex as Lidarr (`:25,196-245`) | An epub is self-contained; an audiobook is many parts | Tree preserved (finding 4). `.epub`/`.cbz` are never unzipped **when named** (`zip.rs:78-81`), and `.cbr`/`.cb7` are never unrarred (`names.rs:106`) | See finding 5: add a content check for obfuscated zip-shaped books |
| B4 | **Audiobook part order.** When tags have no part numbers, parts are assigned in natural filename order (`ImportApprovedBooks.cs:133-141`) | Many MP3 audiobooks are untagged or only lightly tagged | PAR2 restores names. The tag namer that prefixes `NN - ` runs only under `auto_rename` | Order parts by tag track/disc number, then by filename. Warn when names are still obfuscated hashes |
| B5 | **No author gate in `Check`.** It goes straight to ImportPending (`Download/CompletedDownloadService.cs:57-80`, compared with Lidarr at `:85-101`). Import runs with `RemoteBook?.Author` possibly null (`:91`), and the folder path resolves the author from the folder name or file tags (`MediaFiles/DownloadedBooksImportService.cs:156-162`) | Book titles parse poorly, so it relies on tags and metadata search | With a UUID folder name, the folder hint (`ParseBookTitle(directoryInfo.Name)`, `:172`) is lost | bonnyread passes the grab-time parsed release (author, title, format) as the identification override instead of parsing the folder |
| B6 | **Terminal ImportFailed** as soon as any file is not imported (`CompletedDownloadService.cs:105-117`). "All imported" = imported file count ≥ books count (`:123-125`), which is trivially met by one file. Restored after restart by the `DownloadImportIncomplete` event (`TrackedDownloadService.cs:148,272`) | Inherited from Lidarr | – | Same as L4. For audiobooks, count parts, not books |
| B7 | **Failed handling only in `Downloading`** (`Download/FailedDownloadService.cs:66`). Sonarr v4 also handles ImportBlocked. There is no `message`/`source` on MarkAsFailed | Older fork | NZBFast auto-retry parks a job as `Failed` with `auto_retry_at` set | Use the uniform bonnyread state machine. Ignore `Failed` rows while `auto_retry_at` is non-null (or set `auto_retry_mins=0`) |
| B8 | Priority: a book released in the last 14 days is "recent" (`Parser/Model/RemoteBook.cs:28-31`) | | | Ebooks High (they are tiny); audiobooks Normal |

Archive shapes: audiobooks are often RARs of MP3s, sometimes a zip inside a RAR. Ebook packs are often RARs of zips of epubs. NZBFast unwraps nested archives in place up to `nested_max_depth` (default 5), and at the limit it leaves the inner archive packed and still reports **Completed**. m4b releases are sometimes posted as headerless `.001` splits, which take the disk ladder via `splitjoin` and need about 2x space (`nzbfast-daemon/src/job.rs:2382`). For all of these, bonnyread should treat "Completed, but only archives found" as `import_blocked(archive_left)`, as Lidarr's `CheckEmptyResultForIssue` does. It should read `archive_shape` and `unpack_blocked_by` from history.

---

## 4. Whisparr v2 (Sonarr fork; site = series, scene = episode)

| # | Whisparr v2 behaviour (file:line) | Why | NZBFast behaviour | bonnyread recommendation |
|---|---|---|---|---|
| W1 | **External-ID matching** (JAV-style codes such as `MIKR-058`). Pattern `[A-Z]{2,10}[-_](?=[A-Z0-9]*\d)[A-Z0-9]{2,10}` (`Parser/Parser.cs:21,47-66,557-576`) | Many releases carry only a studio code | The PAR2 rename restores the posted name. The `auto_rename` passes could replace it: Movie arm `rename_movie` moves the folder, the Tv arm renames files `Show - SxxEyy`, and `rename_obfuscated_video` names the video after the job name (`naming.rs:657-700`) | Force `auto_rename=false`. Keep the code in bonnyread's grab record. Parse external IDs from the file name, the folder name and the grab title, in that order |
|  | Applied to the download title in `Check` (`Download/CompletedDownloadService.cs:97-132,363-384`) | | | |
|  | Applied to each file name on import (`MediaFiles/DownloadedEpisodesImportService.cs:245-290`) | | | |
|  | One pattern accepts a raw Usenet subject shape, `[01/23] - "CODE..."` (`Parser.cs:55-56`) | Job names are sometimes the raw subject | | |
| W2 | **Blocked matches do not set ImportBlocked.** `SendManualInteractionRequiredNotification` only notifies (`CompletedDownloadService.cs:323-336`) | Older Sonarr base, with ImportBlocked partly patched in | – | Use Sonarr v4 semantics uniformly |
|  | `Check` handles only `Downloading` (`:77`) and `FailedDownloadService` only `Downloading` (`:89`), so a blocked item is re-evaluated on every poll | | | |
|  | Import verification is wrapped in try/catch and falls back to "manual import required" (`:187-200`) | | | |
|  | The Sonarr `MultiSeason` rejection is dropped (`DownloadedEpisodesImportService.cs` vs Sonarr `:206-216`) | | | |
| W3 | **Sample detection uses `isSpecial` = all episodes in season 0** (`MediaFiles/EpisodeImport/DetectSample.cs:49-51`), not the parsed "possible special" (`DownloadedEpisodesImportService.cs:134`) | Scenes are short, so runtime-based sample limits must not eat them | NZBFast deletes a sample only when the name says teaser/sample **and** it is under a fraction of the feature, with an MKV duration veto at 15 min (`nzbfast-unpack/src/smart/sample.rs:258-277`). That runs only under `rename_junk` and only for Movie/Tv base. `skip_samples` is off by default | Keep `skip_samples=false` and `rename_junk=false`. bonnyread's sample rule for adult content must use the per-scene runtime, not a series runtime |
| W4 | Default category `tv` (`Sabnzbd/SabnzbdSettings.cs:42`), the same as Sonarr | Fork artefact | Shares `<out>/tv` with TV. Output is per-job `<cat>/<stem>` so jobs do not collide, but any NZBFast category rule (priority, `move_completed_cats`, `cat_meta.dir`) applies to both | Use a distinct `bonnyread-adult` category |
| W5 | "Recent" = the scene air date is within 14 days (`Parser/Model/RemoteEpisode.cs:36-39`) | | | Adult priority Low or Normal. Never ahead of the user's primary media |

---

## 5. Whisparr-Eros (v3, Radarr fork; scenes and movies as Movie)

| # | Eros behaviour (file:line) | Why | NZBFast behaviour | bonnyread recommendation |
|---|---|---|---|---|
| E1 | **A fuzzy-title grab match blocks auto-import.** The movie was matched by `FuzzyTitle` (threshold `WhisparrFuzzyTitleMatchingThreshold`, default 80, `Configuration/ConfigService.cs:583-586`) and the source was not interactive search, so it sets ImportBlocked (`Download/CompletedDownloadService.cs:109-125`). A rejected single-file import also re-blocks unless the item is already FailedPending (`:176-180`) | Scene titles (`Studio - YYYY-MM-DD - Performer - Title`) are ambiguous, so a best guess is not an identification | Irrelevant to the client. But NZBFast's `identity_lookup` and `rename_identify` could "identify" a scene as a film by runtime and rename it (`naming.rs:720`, gated on `auto_rename`) | Carry "match confidence" from grab to import. Require explicit confirmation for fuzzy matches. Force `identity_lookup=false`. `identify_video` is off with `auto_rename=false` |
| E2 | Scene parse fields: `StudioTitle`, `ReleaseDate`, `Code`, `StashId`. `IsScene` is true when a date, episode, code or StashId is present (`Parser/Model/ParsedMovieInfo.cs:20-66`) | Site/date grouping | Dated dupe key `title/yyyymmdd <tail>`, where the tail keeps the performer/title so distinct same-day scenes do not collide (`job_dupe.rs:97-151`). `Site.23.01.15.*` (two-digit year) produces **no** key. `Site.2023.01.15.*` produces a key. Two encodes of one scene share a key and the upgrade is held | `nzbname=<uuid>` (finding 1) |
| E3 | Default category `whisparr` (`Sabnzbd/SabnzbdSettings.cs:42`). Adds the SAB 4.1 `Sorters` check (`Sabnzbd.cs:548-557`) | | Not pre-registered in NZBFast (`daemon_cats.rs:73-110`). It auto-registers | Pre-create bonnyread's categories through `config&name=categories` and `cat_meta` |
| E4 | Library scan is studio-folder aware (`MediaFiles/SceneDiskScanService.cs`). The download import is Radarr-identical (`DownloadedMovieImportService.cs`, no diff after normalisation) | | – | No client impact |

Adult posts are the most obfuscated and the most often passworded. NZBFast finishes a password-locked job as **Completed** with `password_required=true` (`nzbfast-daemon/src/job.rs:1645-1652`). `sab_warnings` surfaces this only as a warning. It also tries `passwords.txt` and remembered per-poster winners. For the adult categories, bonnyread should treat `password_required` or `unpack_blocked_by` as a failure: blocklist and search again, rather than wait for a manual password. There is also a privacy point: `identity_lookup` sends archive CRCs and names to srrdb, xREL and predb, so force it off. Consider running NZBFast with `NZBFAST_NO_ENRICH=1`, and never enable the indexer or wall.

---

## 6. NZBFast settings to force for bonnyread, by media type

The rename switches are global, so they must be set for the whole NZBFast instance.

| Setting | Value | Why (for these media types) |
|---|---|---|
| `auto_rename` | `false` | Otherwise: Movie folder moves, TV file renames, the obfuscated-video namer and `identify_video`. Cost: no tag-based audio names and no extension recovery (bonnyread sniffs instead, finding 3) |
| `rename_junk`, `rename_media_only` | `false` | Misclassified books/music lose `txt`/`nfo`/`md5`. Adult scenes lose `nfo` |
| `rename_from_nzb` and every `cat_meta.<cat>.nzb_name` | `false` | Renames the folder and the biggest file |
| `identity_lookup` | `false` | Network side effect and privacy (adult). Weak evidence |
| `smart_folders` | none matching bonnyread categories | They override `cat=` and set `tv_sort` |
| `move_completed`, `move_completed_cats`, `write_through(_cats)`, `early_file_publish` | empty / off | Keeps `Completed` a one-step signal |
| `dupe_scope` | `exact`, **and** always `nzbname=<uuid>` | Cross-format and cross-category smart-key holds (MP3→FLAC, ebook→audiobook, encode upgrades) |
| `dupe_action` | `fail` | If anything is still held, it surfaces as a Failed history row instead of a silent paused row at -3. **[Corrected]** With `dupe_action=fail` the duplicate is filed to history with the message "duplicate of … - failed", which `fail_kind()` maps to the catch-all `local` (`nzbfast-daemon/src/daemon_enqueue.rs:622-645`, `nzbfast-core/src/failkind.rs:426-444`), so the adapter could only recognise it by text. The design keeps the default `pause` and treats `held[]` in the `addfile` reply as the typed signal. |
| `skip_samples` | `false` | Never skip data on name heuristics (short scenes, music "sample" tracks) |
| `nested_max_depth` | default 5 (or higher) | Audiobook and ebook packs nest zip-in-rar |
| `par_cleanup`, `write_manifest` | keep | Harmless. bonnyread ignores `.nzbfast.*` dotfiles |
| `auto_retry_mins` | `0`, or honour `auto_retry_at` | bonnyread owns the retry and blocklist decision |
| `arr_giveup_threshold`, `alt_auto_search`, `alt_auto_switch` | `0` / off | Give-up calls Sonarr/Radarr-shaped v3 endpoints only (`giveup.rs`). Lidarr and Readarr are explicitly out |
| Categories (`categories` + `cat_meta`) | `bonnyread-music`, `bonnyread-ebook`, `bonnyread-audiobook`, `bonnyread-adult` (plus tv/movies) | Separate folders and per-category default priority. Always send an explicit `cat` (an empty one triggers `infer_category` from NZB meta or groups) |
| Priority (`cat_meta.priority` or per add) | ebook 1, music 1, audiobook 0, adult -1; never 2 | Single download lane (finding 7). Force bypasses pause and quota |

Completion rule, applied to every type: history `status=Completed`, `move_pending=false`, `password_required=false`, `unpack_blocked_by==""`, and `auto_retry_at` null on Failed. Then import from `storage`, and walk the tree recursively, because disc and part subfolders are real.

---

## 7. Gaps and upstream asks

1. **A per-category (or separate) switch for "repair obfuscated names only".** Tag-based audio naming and extension recovery should not come bundled with `auto_rename`'s film and TV reshaping (`naming.rs:657-700`). Until then, bonnyread content-sniffs.
2. **An EPUB/ODF/OOXML content guard for offset-0 zips**, not only stubbed ones (`zip.rs:575-594`). Needs a repro with a hash-named `.epub` and no PAR2 names.
3. **A way to disable dupe detection, or to scope it by category.** Today it is `pause|discard|fail` only, and the smart key ignores category. The UUID `nzbname` is a workaround that also throws away NZBFast's name-based classification, which bonnyread does not want anyway.
4. **An API that lists a completed job's final files.** `get_files` lists NZB inputs only. For albums and audiobooks with dozens of files, bonnyread walks the directory.
5. **Census tolerance for music and book furniture** (`jpg`, `cue`, `log`, `m3u`) that no PAR2 set covers (`smart.rs:271-278` `is_junk_ext`), so a lost cover image does not fail a whole album. **(inf)**, needs a test.
6. **Correlation metadata.** Only NZBGet JSON-RPC `append` `PPParameters` (base64 path) persist and echo free-form keys. bonnyread can put its media type and grab id there if it uses that ingest path. Otherwise it keys everything on the returned `nzo_id`.
7. **CUE+image splitting and multi-disc/part ordering** are importer work. NZBFast neither helps nor harms, as long as the tree is preserved.
