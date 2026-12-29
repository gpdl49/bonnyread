# Architecture, planning and implementation review

Written 2026-12-27, revised 2026-12-28 after your review (`3bffd15179`). It covers the code at commit `866d6785`. Item IDs are unchanged.

**Status.** This revision records your answers and what follows from them. Approved 2026-12-29 and recorded as D34–D42 in [`decisions.md`](../decisions.md). The [delivery plan](../delivery-plan.md) splits the work into tasks.

**Outcome labels.** *Agreed*: you marked it right. *Changed*: revised after your feedback. *Rejected*: you marked the proposal wrong. Text marked **Interpretation** is my reading of a marked assumption without a comment, so check it first.

**Evidence labels.** *Code*: read in the source. *CI*: a workflow result. *Reported*: found by a documentation check and not independently re-read. *Inferred*: a conclusion, not an observation. No tests were run for this review.

## What your answers change overall

1. **You are the only expected user in the near term.** Features that protect or inform other people move out of P1, and the pre-release tag stops being a milestone.
2. **P1 runs on Kubernetes only (E-D18).** Desktop apps, native packages and service installers become low priority.
3. **PostgreSQL becomes the P1 database (D-3).** SQLite is kept for testing.
4. **The code is restructured now (A5)**, before the feature work.
5. **Adult content is removed from the product (E-D2).**
6. **High availability is designed for in P1 and completed in P2 (B5).**
7. **Public trackers matter and private trackers do not (A1).**

### Points to check first

These are places where two answers pull against each other, or where I had to interpret one.

| # | Point | How this revision resolves it |
|---|---|---|
| 1 | You agreed to support PostgreSQL and SQLite (E-D13), but said SQLite is only for testing (D-3) | PostgreSQL is the only supported database for real use. SQLite stays for tests and development. The desktop app's database is decided when desktop work resumes |
| 2 | You agreed to bundle `ffprobe` in the packages (B2), but P1 is Kubernetes only | It stays agreed, but is done when package work resumes. The container image already has it |
| 3 | You agreed that TV gaps block the P1 exit (C1), but marked default scene numbering as not needed (B1) | Standard and daily series are in P1. Anime and scene-numbered series follow with TheXEM, after P1 |
| 4 | You rejected the disk cost of keeping completed downloads (D-1) | Deletion after a successful import stays the default |
| 5 | You said users will rarely know an archive password (A4-Q9) | A locked download fails, is blocklisted and triggers a search for another release |
| 6 | You marked both of C5's assumptions wrong | Images stay public. The legal review waits until P1 is finished |

## Part A. Decisions needed

### A1. TV acquisition is narrower than movie acquisition

**Outcome: Changed.** Close the gaps for public trackers and Usenet. Private tracker support is not required.

RSS and IRC are evaluated for movies only. Automatic TV grabs accept Newznab results only. Every TV search spends the budget reserved for interactive use. Daily, anime and scene-numbered series are never grabbed automatically.

**In P1:**
- Automatic TV grabs from every indexer type that supports public trackers, and from Newznab.
- RSS for TV.
- Correct budget use for automatic TV searches.
- Daily series.
- A public tracker catalogue (below).
- Proxy support that is checked end to end (below).

**After P1:** IRC for TV, because announce channels mainly serve private trackers (*Inferred*); live checks of private tracker drivers; anime and scene-numbered series (B1).

**Public tracker catalogue.** Bonnyread already fetches Prowlarr's definitions, 81 of which are marked public (557 in total, 476 not public). Today the user has to type a definition's file name to add one. P1 adds a searchable list of public trackers that can be added in one step.
- The list is fetched at first start and not built into the application. That keeps D5, which you agreed to: definitions are never embedded or distributed.
- Trackers that Bonnyread cannot run yet are shown as unsupported. The popular `1337x` is one of them, because its definition uses a selector type the engine lacks. Supporting that selector type is part of this work, since it accounts for 45 of the 60 known definition failures.

**Proxy support.** This is largely built: HTTP and SOCKS5 proxies, a default proxy, a proxy per indexer and per IRC network, and FlareSolverr-compatible solvers, with settings pages. What remains is to test search, download and solver traffic through a real proxy, and to confirm that nothing bypasses it.

- **Evidence:** *Code*: `internal/app/tv_autograb.go:371`, `internal/app/indexer_jobs.go:128`, `internal/app/backlog_scheduler.go:391`, `web/src/lib/indexers/Indexers.svelte:316`, `/api/v1/settings/proxies` in `api/openapi.yaml`, `internal/platform/httpx/dialer.go`. [OPN-216](../spec/15-open-items.md).

### A2. TV files are never upgraded

**Outcome: Agreed.** TV quality upgrades are P1 work and block the P1 exit.

- **Evidence:** *Code*: `checkTVSlotAcquirable` in `internal/platform/store/tv_acquisition.go`. [OPN-217](../spec/15-open-items.md).

### A3. Season packs skip several safeguards

**Outcome: Agreed.** Packs reach parity with single episodes before P1 exits. The gaps are upgrades, notifications, media server refresh, the content check, probe-based sample detection, download policies, automatic redownload and startup recovery.

You were unsure whether notifications and the content check matter most. All the gaps have to close, so the order only affects sequencing. The revised order puts data safety first:
1. the content check and sample detection, which stop bad files entering the library;
2. startup recovery and download policies;
3. notifications and media server refresh;
4. upgrades and automatic redownload.

- **Evidence:** *Code*: `internal/app/tv_pack_*.go`. *Reported*: some skipped checks. [OPN-217](../spec/15-open-items.md).

### A4. NZBFast integration

**Outcome: Changed for Q4, Q6 and Q9. Agreed as built for the rest.**

**Q4 and Q6: ship a supported version in the Helm chart.** The chart will deploy NZBFast at the version Bonnyread supports, and an external instance stays possible.
- The chart references NZBFast's own published image or chart. Bonnyread does not redistribute the program, so GPL source duties do not arise from the chart (this follows the integration design and is not legal advice).
- Renovate proposes each new NZBFast version as a pull request. The pull request runs the qualification tests against that version, and only a passing version becomes the supported one. This repository has no Renovate configuration yet, and the current qualification script is written for v1.11.0 only.
- Bonnyread accepts the range of versions that passed. A newer, untested version raises a warning and does not stop downloads. Settings drift that threatens imports still blocks.
- NZBFast and Bonnyread use different default user IDs (65534 and 65532), so the chart must set a shared user or group.

You were unsure about the release pace. The main releases since v1.7.1 came 11 to 21 days apart (26 September, 14 October, 25 October, 10 November, 1 December), so "weekly" was wrong. Expect one or two test runs a month.

**Q9: password-locked downloads.** Interpretation: a password prompt is not worth building. A locked download fails, the release is blocklisted, and Bonnyread searches for another. How often this happens is unknown, so it is low priority within P1, and the live trial (C4) can show whether it matters.

**The rest, as built for P1:**

| Question | P1 behaviour | Later |
|---|---|---|
| Q1 Submission | Bonnyread uploads the NZB | – |
| Q2 Observation | Polls queue and history | Revisioned dashboard, if polling proves costly |
| Q3 Settings control | Verifies; blocks on unsafe drift. The bundled instance is preconfigured | One-click apply |
| Q5 Instances | One | Several, needed for P2 high availability (B5) |
| Q7 Availability check | Not built | Optional |
| Q8 Retry | NZBFast's own retry only | Further retry in Bonnyread |
| Q10 Priority | Constant | By kind and source |
| Q11 One release for several titles | Within one title only | Across titles |
| Q12 Media facts | Not used | Optional |
| Q13 Upstream requests | Not planned | – |

You were unsure whether attaching within one title is enough. It affects releases that span titles, such as film collections. In P1 these need a manual import (*Inferred*).

- **Evidence:** *Code*: `internal/domain/downloads/nzbfast/client.go`, `internal/domain/downloads/nzbfast/settings.go`, `charts/bonnyread/values.yaml`, `scripts/qualify-nzbfast.py`. NZBFast's GitHub releases, read 2026-12-28. [`audit/homestacks.md`](../audit/homestacks.md). [OPN-218](../spec/15-open-items.md).

### A5. The package structure does not match the architecture

**Outcome: Proposal rejected. Restructure now.**

The specified structure is `platform/`, `domain/` and `kinds/`, with a module registrar and a test that enforces dependencies. The code is flat, and `internal/app` alone holds about 53,500 lines of non-test Go in 192 files.

**Approach:**
- Do it first, before the TV work, because both change the same files.
- Move code in steps that do not change behaviour. Each step keeps the full test suite passing and is merged before the next.
- Start with the registrar and the dependency test, so new violations fail in CI. Then move the platform packages, then the shared domain code, then split movie and TV workflows out of `internal/app` into kinds.
- Pause other work on `internal/app` while its parts move.
- Remove adult content first (E-D2), so it is not moved and then deleted.

**Risk:** the move conflicts with any parallel branch. No pull requests were open when this was written, which makes now a good time.

- **Evidence:** *Code*: directory layout and line counts. ARC-021–028, RDM-003, [OPN-219](../spec/15-open-items.md).

### A6. Account recovery and access

**Outcome: Changed. None of these blocks a pre-release.**

- **Owner password reset.** Needed, but not before the first tag, since nobody else will use it. It stays in P1 as a small command, because you would otherwise have no supported way back into your own instance.
- **Device and session revocation.** Interpretation: moved after P1, together with session listing. Neither is more urgent than the other. With no desktop app in P1, few devices will be paired.
- **Live updates for Requesters.** Not in P1, but required in the application. Planned for P2.
- **Custom roles.** Moved after P1.

You were unsure about two points on live updates:
- *Can Requesters refresh to see progress?* Yes. The Requester role can read requests.
- *Would the stream need filtering?* Yes. It already drops events whose permission the user lacks, so library events would stay hidden. It would also need request events limited to the user's own requests, which I did not find.

- **Evidence:** *Code*: `internal/app/auth_roles.go`, `internal/httpapi/events.go:183`.

### A7. Automatic renames after metadata changes

**Outcome: Agreed.** When renaming is on, a metadata change queues a rename for that title.

You were unsure about files that are seeding or playing:
- **Seeding:** normally the library file is a separate hardlink or copy, so renaming it does not affect the torrent. A library file that is itself the seeding file would break, so the job must skip those.
- **Playing:** on Linux, a stream that is already open continues. The media server needs a refresh to find the new path, so the job must trigger one.

Both answers are *Inferred*, and both become acceptance tests.

- **Evidence:** *Code*: `internal/app/naming_rename_apply.go`. [OPN-213](../spec/15-open-items.md).

## Part B. Decisions whose assumptions did not hold

### B1. D33: TheXEM covers scene mappings

**Outcome: Changed.** TheXEM is not needed for P1. The client exists, but nothing calls it.

- P1 uses TVDB numbering only. D33's result stands (no separate mapping repository), but its reason has to be corrected.
- TheXEM, anime and scene-numbered series move after P1. The requirements that place them in P1 (MET-022–024, RDM-005) need amending.
- You were unsure whether TheXEM is reliable. Check that before connecting it, and make sure Bonnyread keeps working from stored mappings when it is down.

- **Evidence:** *Code*: `ApplyXEMMappings` has no production caller. [OPN-215](../spec/15-open-items.md).

### B2. D31: installs come with ffprobe

**Outcome: Agreed, and scheduled with the package work.** Bundle `ffprobe` in the `.deb`, `.rpm` and Windows packages. The container image already includes it, so P1 on Kubernetes is not affected.

- **Evidence:** [OPN-220](../spec/15-open-items.md), [`packaging.md`](../packaging.md).

### B3. D32: official builds carry the project keys

**Outcome: Agreed.** Only the jobs that build official releases receive the TMDb and TVDB keys. Images built from every push to `main` do not. Until there is an official release, you supply your own keys.

- **Open point:** TVDB's public terms do not say clearly whether a project key may ship in a published program. This belongs in the legal review.
- **Evidence:** *Code*: `Dockerfile:60`, `.github/workflows/image.yaml`.

### B4. API compatibility and the pre-release tag

**Outcome: Changed.** API compatibility is not enforced from a pre-release. Enforcement against a release begins with the first stable one.

- `scripts/p1-release-tag` stays as it is. It recognises stable tags only, for both API checks and destructive migrations.
- D32's reason for an early tag was mostly to provide this baseline, so the tag no longer has a deadline.
- E1.5 (rolling upgrade from a real earlier build) moves to P2 with high availability.

- **Evidence:** *Code*: `scripts/p1-release-tag`, `scripts/check-api-compatibility`.

### B5. High availability

**Outcome: Changed.** Keep the architecture ready for high availability in P1, and complete it in P2.

**In P1:** one replica on PostgreSQL. The existing two-process PostgreSQL tests stay in CI so the design does not erode. New code must not assume a single node.

**In P2:** several replicas, configurable worker pools, rolling upgrades and failover tests.

**NZBFast:** you marked a single instance as unacceptable in a highly available setup. P2 must therefore support several NZBFast instances and choose between them. This amends D21, which accepted one instance as a single point of failure. NZBFast remains the only Usenet client, as you agreed. A download running on a failed instance still has to wait or be fetched again, and P2's design has to say which.

- **Evidence:** *Code*: `internal/platform/store/store.go`. [`internal/platform/store/CONFORMANCE.md`](../../internal/platform/store/CONFORMANCE.md).

## Part C. Planning

### C1. P1 scope and exit

**Outcome: Agreed**, with the exit criteria changed by your other answers.

P1 is TV, movies, indexers, profiles, downloads and requests, on Kubernetes with PostgreSQL.

| Criterion | State | Change |
|---|---|---|
| E1.1 Parser corpora | Met | – |
| E1.2 Cardigann definitions | Partly met: 60 known failures; recorded responses cover 4 | Limit P1 to public trackers |
| E1.3 Custom-format tests | Open: disagreements not reported upstream | – |
| E1.4 Two-node conformance | Tests run in CI | Keep the tests; the exit claim moves to P2 |
| E1.5 Rolling upgrade | Partly met | Moves to P2 |
| E1.6 SQLite to PostgreSQL copy | Tests exist | No longer needed for P1 |
| E1.7 Security invariants | Recorded as met | – |
| E1.8 Desktop first run | Passed at `e934f5f6`; at `866d6785` its macOS job was cancelled | Moves out of P1 |
| E1.9 P1 spikes | Met | – |
| E1.10 TVDB outcome | Met | – |
| **New** TV automation | Not met | Monitor, grab automatically, import and upgrade TV, from Usenet and from a public torrent tracker |
| **New** Helm deployment | Not met | Install and upgrade the chart with bundled NZBFast and PostgreSQL |

### C2. Order of work

**Outcome: Changed.** The first tag is only a technical marker, so nothing waits for it. Tag whenever `main` is green and a marker is useful.

The order that follows from your answers:
1. Get `main` green, and adopt the merge rule in C3.
2. Update the decisions and specification.
3. Remove adult content, then restructure (A5).
4. TV acquisition, TV upgrades and season pack parity (A1–A3).
5. Movie metadata refresh and release dates (D-9).
6. The Helm chart with NZBFast, and PostgreSQL as its default. This does not depend on the restructure and can run beside it.
7. Live trial (C4), then the remaining P1 items.

**State of `main`:** *CI*: `Check` failed at `866d6785` on one Go test, `TestClientActionFinalFailure`. The browser test that failed on the previous commit no longer does. I have not investigated whether the new failure is a defect or a timing problem.

### C3. Merge pace

**Outcome: Agreed.** A completed `Check` is required before the next dependent merge.

This matters more during the restructure. `Check` runs that newer merges cancel do not count as completed.

### C4. Live trial

**Outcome: Changed.** The trial is no longer tied to a tag. It happens on your cluster when TV automation and the Helm chart are ready, and before Bonnyread manages your real library.

- Use a small separate library and separate download clients.
- Check NZBFast deletion after import (D-1), password-locked downloads (A4), public trackers through a proxy (A1), and the time taken with a realistic library.

- **Evidence:** [`first-live-qualification.md`](../audit/first-live-qualification.md).

### C5. Public development images and the legal review

**Outcome: Changed.** Interpretation: images built from `main` can stay public and are not treated as a public release. The legal review takes place after P1 is finished and before the first public release.

- This records your position on what counts as a release. It is not a legal finding.
- Two protections stay in place meanwhile: no project keys in these images (B3), and no Dictionarry snapshot or Arr test data in them (D24, OPN-062).
- **Remaining risk:** if the review rejects something, such as the approach to indexer definitions, finished P1 work has to change.

- **Evidence:** *Code*: the `publish` job in `.github/workflows/image.yaml`.

## Part D. Implementation choices

### D-1. NZBFast data is deleted after import

**Outcome: Changed.** Interpretation: deletion after a successful import stays the default, because keeping a second copy costs too much disk space.

Safeguards:
- Deletion is scheduled only as part of recording a successful import (*Reported*).
- The first checks in the live trial run with `BONNYREAD_NZBFAST_REMOVE_COMPLETED` turned off, on a test library. Turn it back on once imports are shown to be correct.

- **Evidence:** *Code*: `internal/app/download_cleanup.go:85`. DLD-104.

### D-2. An uncertain submission is never retried

**Outcome: Agreed.** You were unsure that lost replies are rare, and it has not been measured. P1 therefore adds an alert for downloads that stay unresolved (DLD-046), and the live trial counts them.

- **Evidence:** *Code*: `ClaimTVAddIntent` in `internal/platform/store/tv_acquisition.go`.

### D-3. SQLite

**Outcome: Changed.** SQLite is for testing only, so its speed with large libraries does not matter and no tuning is planned.

**Consequences:**
- PostgreSQL is the only supported database for real use. This amends D13, D20 and D22.
- The Helm chart currently defaults to SQLite and has to default to PostgreSQL.
- The planned Centerpoint deployment used SQLite and has to change.
- SQLite tests stay, because they are fast and need no server. PostgreSQL tests become the ones that decide a release.
- The specified SQLite read pool (PLT-005) and SQLite backup work are dropped from P1.
- PostgreSQL backups are the operator's job in the current design. The deployment guide has to show how to do this.
- The desktop app was designed around SQLite. That is decided when desktop work resumes.

- **Evidence:** *Code*: `internal/platform/storage/sqlite.go:60`, `charts/bonnyread/values.yaml`.

### D-4. Configuration through environment variables only

**Outcome: Agreed.** This suits Kubernetes. The specification drops the configuration file, command-line overrides and pinning for P1, and gets one naming scheme.

### D-5. Upgrade compatibility through migration markers

**Outcome: Agreed.** PLT-009 is updated to describe the markers.

### D-6. IRC announces go through a job queue

**Outcome: Agreed.** You were unsure about duplicates on several nodes. P1 runs one replica, so the unprotected final grab cannot race between nodes. It becomes a P2 requirement with high availability.

### D-7. First start needs the network for profiles

**Outcome: Agreed.** Whether Dictionarry will add a licence is unknown until someone asks. Asking is a small task for you or, with your approval, for me. Nothing in P1 depends on the answer.

### D-8. Requesters are told when a request becomes available

**Outcome: Agreed.** This is in P1. It is a single notification and does not need the live updates that moved to P2 (A6).

### D-9. Other unbuilt requirements

**Outcome: Changed.** You marked as wrong that movies work well enough without metadata refresh or release dates, so both are in P1. You were unsure about the rest, so this is a proposal:

| Requirement | Proposal | Reason |
|---|---|---|
| Movie metadata refresh | **P1** | Your answer |
| Movie release dates and minimum availability | **P1** | Your answer; also stops searches for unreleased films |
| Structured logs with secrets removed | **P1** | Needed to run on Kubernetes safely |
| Replacing a running download with a better one | **P1** | Belongs with upgrades (A2) |
| Job listing and cancellation | **P1** | Needed to operate the live trial |
| Tags and automatic tagging | After P1 | One user; slots cover the main need |
| Movie collections | After P1 | Not needed to acquire or upgrade films |
| More import list types | After P1 | A custom JSON list works today |
| Log viewer in the application | After P1 | Kubernetes tools cover it |
| Custom indexer definitions | After P1 | The public catalogue comes first |
| Automatic updates of IRC definitions | After P1 | IRC mainly serves private trackers |
| Desktop installers | Low priority | E-D18 |

## Part E. Existing decisions

### E-1. Product scope

- **D2 (changed):** one application in three phases, without adult content:
  - **P1:** TV, movies, indexers, profiles, downloads and requests.
  - **P2:** subtitles, music, and completed high availability.
  - **P3:** books and comics.
- **D10 (withdrawn):** adult content is out of scope. The specification, the media kind in about ten database tables, the role setting for adult access, and the planned StashDB and ThePornDB sources are removed. D25 allows the database change before the first release. The filter that hides adult results from TMDb must stay.
- **D11 (agreed):** direct downloads remain an isolated module in P3, for comics.
- **D4 and D20 (agreed):** version slots, where one download can fill several.
- **D7 (agreed):** no compatibility with Arr or Seerr APIs.
- **D16 (agreed):** racing mode and the self-updater come later.
- **D19 (agreed):** preserve what the reference applications achieve, not how.

### E-2. Technology

- **D22, D6 and D12 (agreed):** a Go server, a SvelteKit client, a Tauri desktop app and River jobs. The desktop app is low priority. With PostgreSQL in real use, River's experimental SQLite support affects tests only.
- **D13 and D20 (agreed, narrowed by D-3):** ent and Atlas, with PostgreSQL for real use and SQLite for tests.
- **D15 and D27 (agreed):** WebAssembly plug-ins, with a Go kit only in P1.
- **D26 (agreed):** Mustache notification templates.
- **D1 and D8 (changed):** keep the ported Arr parsers for now, and make it possible to replace them.
  - Put the parser behind one interface during the restructure (A5). Callers use the results and not the implementation. No such interface exists today.
  - The test corpora describe results, so they can judge a new engine too.
  - Matching Sonarr and Radarr is the starting point and not a permanent goal. A new engine may differ where a difference is deliberate and listed.
  - You were unsure about speed. Measure parsing time on a full RSS page during P1. Every match already has a time limit.

### E-3. Data, licensing and security

- **D3 and D20 (agreed):** no hosted services; TVDB for TV and TMDb for movies.
- **D5 and D24 (agreed):** AGPL-3.0, with definitions and Arr test data kept out.
- **D9 and D28 (agreed):** PCD profile databases, published by direct push.
- **D16 (agreed):** secrets are stored unencrypted in the database, which relies on disk or database encryption.
- **D17 and D33 (changed):** request limits are off by default. An administrator can set them for everyone or per user. This reverses the default of 10 movies and 10 seasons per 7 days that D33 confirmed. The sign-in methods and local pairing are unchanged.

### E-4. Clients, deployment and release

- **D18 (added; it was missing):** P1 supports Kubernetes only. The specified range also covered single-user desktop installs, native packages and system services. Those stay in the design at low priority. Existing builds are kept only while they cost little to maintain, and they do not block a P1 merge or exit.
- **D21 (agreed, amended for P2 by B5):** NZBFast is the only Usenet client.
- **D29 (reopened):** evaluate existing libraries before keeping Bonnyread's own torrent clients.
  - All four clients are our own code: about 1,320 lines for rTorrent, 800 for Deluge, 650 for qBittorrent and 510 for Transmission. The evaluation covers all four, including the earlier Transmission decision (OPN-210).
  - Candidates: `autobrr/go-qbittorrent`, `autobrr/go-rtorrent`, `autobrr/go-deluge` and `hekmon/transmissionrpc`. The last three saw commits in 2026 and are not archived. I have not evaluated their code.
  - A library is adopted if it works through Bonnyread's proxy and HTTP rules, never silently repeats an uncertain add, keeps secrets out of errors, and passes the same tests.
  - You were unsure whether the fixtures match the real programs. Run both options against real clients in containers, which answers that and compares upkeep.
  - Do qBittorrent first. The result can differ per client.
- **D32 (agreed, with B4):** pre-releases are unsigned, and no tag has a deadline.
- **D23, D25 and D30 (agreed):** naming truncation, destructive migrations before the first release, and season packs as Downloads.

## Updates needed in the decisions and specification

D34–D42 in [`decisions.md`](../decisions.md), the roadmap and the open items now record these. The area files follow in task T02 of the [delivery plan](../delivery-plan.md).

| Subject | Records to amend |
|---|---|
| Adult content removed | D2, D10, D1, D3, D20; RDM-011, RDM-012; the adult parts of files 02–08, 10 and 14 |
| Kubernetes-only P1 | D12, D18, D31; RDM-005, RDM-007 (E1.8); files 11 and 13 |
| PostgreSQL for real use | D13, D20, D22; DEP-015, DEP-054; PLT-005; E1.6 |
| High availability in P2 | D14, D21; RDM-007 (E1.4, E1.5), RDM-008 |
| Restructure now | OPN-219 closed; ARC-021–028 confirmed |
| Parser interface | D8; files 01 and 04 |
| TV scope, public trackers | OPN-216, OPN-217; E1.2 and the new exit criteria |
| TheXEM after P1 | D33; OPN-215; MET-022–024; RDM-005 |
| NZBFast in the chart, version range, locked downloads | D21; OPN-218; file 13; `design/nzbfast-integration.md` §16 |
| Torrent client libraries | D29, OPN-210, OPN-211; DLD-027 |
| Request limits off by default | D33, OPN-021; IAM-080 |
| Pre-release tag and API baseline | D32 |
| Legal review timing | D32, RDM-020 |
| Configuration and migration markers | PLT-009, PLT-014–021; DEP-061, DEP-063; OPN-135 |
| Items moved after P1 | IAM-025 (e-mail reset only), IAM-056, IAM-073; API-061; the D-9 table |

## Next step: the delivery plan

After you have checked this revision, the plan will split all remaining work into tasks for subagents. Each task will name the files it owns, what it depends on, its acceptance tests and whether it can run in parallel. It will follow the order in C2.

## What this review did not check

- Behaviour at runtime, performance, or whether existing tests cover each path.
- Every requirement in the specification. The lists of gaps may be incomplete.
- The code of the candidate torrent client libraries, and TheXEM's reliability.
- `api/openapi/first-live.yaml`, where at least one description is out of date (near line 5828).
