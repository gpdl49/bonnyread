# Bonnyread delivery plan

Written 2026-12-29 from the approved [architecture review](reviews/2026-12-27-architecture-review.md) and decisions [D34–D42](decisions.md). It covers all remaining work. P1 is split into tasks that can each go to one subagent. P2 and P3 are split into work packages, which become tasks when their phase starts, because their file paths depend on the restructure.

## How the work runs

- **Agents.** GPT-6.2-Sol through Codex on the Mac mini, one thread and one worktree per task. The coordinating thread writes the briefs, reviews each pull request, owns this plan and resolves conflicts between tasks.
- **Definition of done.** A pull request with tests for the new behaviour, spec status notes updated, and a completed, passing `Check`. A cancelled run does not count (D42).
- **Merging.** The user approves each batch of merges. A task starts only when everything in its *After* column is merged, except that a brief may name a branch to build on.
- **File ownership.** A task edits only the files it owns. If it needs another file, it reports the change to the coordinator. Generated files (`internal/store/ent`, `internal/httpapi/gen`, `web/src/lib/schema.d.ts`) are regenerated and never merged by hand.
- **Shared files.** Only one open task at a time may change the database schema and migrations, and only one may change `api/openapi`. Tasks that need them are marked **S** (schema) and **A** (API). The coordinator orders them.
- **Paths.** Tasks in stages 3 to 6 name today's paths. T07's mapping gives the new ones after the restructure.

## Stage 1: Start now

These tasks do not depend on each other's files.

| Task | Work | Owns | After | Accepted when |
|---|---|---|---|---|
| T01 | Fix `TestClientActionFinalFailure` | `internal/app/download_client_actions*`, seeding test harness | – | Root cause is shown; the test passes repeatedly under `-race`; `Check` is green |
| T02 | Carry D34–D42 into the area specifications and designs | `docs/spec/00`–`13`, `docs/design/`, other current docs | – | No current requirement contradicts D34–D42; removed requirements keep their IDs, marked withdrawn |
| T03 **S A** | Remove adult content (D34) | Every non-docs file that names it; new migrations for both databases | – | No adult kind or access setting in schema, API or UI; the TMDb adult filter and its tests remain; a populated database upgrades |
| T04 | Helm chart: PostgreSQL default and bundled NZBFast (D35, D39) | `charts/`, `scripts/check-chart`, `chart.yaml` workflow | – | Install and upgrade tests pass on a throwaway cluster with both bundled; an external instance of each still works; both processes can read and write the shared files |
| T05 | NZBFast version range and Renovate (D39) | `internal/nzbfast/`, `scripts/qualify-nzbfast.py`, a qualification workflow, Renovate configuration | – | Tested versions are accepted; a newer one warns; an older one and unsafe settings block; an update pull request runs qualification |
| T06 | Evaluate torrent client libraries (D40) | `spike/torrentclients/` | – | A report per client against D40's criteria, from real clients in containers, with a recommendation |
| T07 | Restructure contract (D37) | `docs/design/restructure.md` | – | Every package and every `internal/app` file has a target; the steps are ordered, each can be merged alone; the parser interface and the registrar are specified |
| T08 | Templated selectors in the Cardigann engine (D38) | `internal/acquisition/cardigann/` | – | The 45 definitions blocked by templated selectors, `1337x` among them, leave the expected-failures list or have another stated cause |
| T09 | Audit P1 coverage | `docs/audit/p1-coverage.md` | – | Every P1 **MUST** is marked built, covered by a task here, moved by a decision, or a gap |

T09's gaps come back to the user as a list with a proposal for each: P1 or later. Accepted ones are added to this plan.

## Stage 2: Restructure

One task at a time changes `internal/app`. T07 may refine this split. No step changes behaviour, and no feature task that touches `internal/app` is open during it.

| Task | Work | After | Accepted when |
|---|---|---|---|
| R1 | Registrar, module interface, and the dependency test with a list of today's violations | T01, T03, T07 | A new violation fails CI; the list can only shrink |
| R2 | Move platform packages, including the store and ent schema | R1 | Full suite passes; the generated code has no other difference than import paths |
| R3 | Move shared domain packages; put the release parser behind its interface | R2 | No caller uses the parser's implementation; all parser corpora pass; parsing time for a full RSS page is recorded |
| R4 | Move platform services out of `internal/app`: notifications, backups, health, plug-ins, nodes, schedules | R3 | Full suite passes; the violation list shrinks |
| R5 | Move identity and access, then requests and issues | R4 | As R4, and the security invariant tests pass unchanged |
| R6 | Move indexers, IRC, profiles and evaluation | R5 | As R4 |
| R7 | Move downloads, seeding, imports, naming and library scans | R6 | As R4 |
| R8 | Split movie and TV workflows into `kinds/movie` and `kinds/tv` | R7 | The violation list is empty; the kinds do not import each other |

## Stage 3: TV automation

Tasks in different tracks can run together. Tasks within a track run in order.

| Task | Track | Work | After | Accepted when |
|---|---|---|---|---|
| V1 | Acquire | Automatic TV grabs from Newznab, Torznab, RSS and Cardigann indexers; correct budget class | R8 | Each type grabs an episode in a test; an automatic search never spends the interactive reserve |
| V2 | Acquire | RSS for TV, including season packs | V1 | One feed page is matched against monitored movies and episodes with no duplicate grab |
| V3 | Acquire | Daily series | V2 | A daily episode is searched, matched by air date, grabbed and imported |
| V4 **A** | Trackers | Public tracker catalogue: API and searchable UI | R8, T08 | A public tracker is added by search in one step; unsupported ones say why; nothing is embedded in the build |
| V5 | Trackers | Proxy test for search, download and solver traffic | R8 | With direct access blocked, all three work through HTTP and SOCKS5 proxies and nothing bypasses them |
| V6 **S** | Upgrade | Quality upgrades for single episodes | R8 | A better release replaces the file, the old file goes to the recycle bin, and the cutoff stops further upgrades |
| V7 | Packs | Content check and probe-based sample detection for packs | R8 | A pack with a dangerous file or a sample is refused, as for one episode |
| V8 | Packs | Startup import recovery and download policies for packs | V7 | A restart at each import step recovers without a duplicate or lost file |
| V9 | Packs | Notifications and media server refresh for packs | V8 | Grab, block and import each notify once; the server refreshes after import |
| V10 | Packs | Pack upgrades and automatic redownload | V6, V9 | A pack replaces only the episodes it improves; a failed pack triggers another search |
| V11 **S** | Upgrade | Supersede a running download, for movies and TV (OPN-009, OPN-106) | V6 | Only the affected target is superseded; a private torrent is kept |
| V12 | – | End-to-end test for exit criterion E1.11 | V3, V4, V10, V11 | Standard and daily series pass from Usenet and from a public-tracker fixture |

## Stage 4: Movies and renaming

| Task | Work | After | Accepted when |
|---|---|---|---|
| M1 **S** | Movie metadata refresh, driven by TMDb changes with an age limit | R8 | A changed movie updates without a user action; an unchanged one costs no full fetch |
| M2 **S A** | Movie release dates and minimum availability | M1 | An unreleased movie is not searched until its chosen availability |
| M3 | Automatic rename after a metadata change (D41) | M1 | Only affected titles are renamed; seeding files are skipped; the media server refreshes; an open stream continues on Linux |

## Stage 5: Operation and policy

These run beside stages 3 and 4 when their owned files do not overlap.

| Task | Work | After | Accepted when |
|---|---|---|---|
| P1 | Structured logs with secrets removed | R4 | Known secret shapes never appear in log output, including in errors from clients |
| P2 **A** | List and cancel jobs, API and UI | R4 | Running and queued jobs are listed; cancelling one leaves its data consistent |
| P3 | Owner password reset command | R5 | It works from a shell in the container, revokes the Owner's sessions and is audited |
| P4 **A** | Request limits off by default (D41) | R5 | A new install has no limits; limits set for everyone or per user are enforced; existing explicit limits are kept |
| P5 | Notify a requester when a request becomes available | R5 | One notification per request, only to its requester |
| P6 | Alert on downloads that stay unresolved (DLD-046) | R7 | The alert opens after the set time and clears when resolved; the add is never repeated |
| P7 | Locked downloads fail, are blocklisted and searched again | R7 | A locked NZB fixture leads to a grab of a different release |
| P8 | Environment variables with one naming scheme | R4, T04 | Chart, code and docs use the same names; an unknown `BONNYREAD_` name is reported |
| P9 | Project keys in official release builds only | T01 | A release build has the keys; a build from `main` or a pull request does not; keys never appear in logs |
| P10 | Adopt torrent libraries, one task per client that T06 recommends and D40 then records | T06, R7 | The same client tests pass; the native code for that client is deleted |
| P11 | Custom-format disagreements (E1.3) | – | Each is fixed or drafted as an upstream report; the user approves before anything is posted |
| P12 | Operator guide: install, upgrade, PostgreSQL backup and restore | T04 | The steps are run as written on a throwaway cluster |

## Stage 6: Live trial and P1 exit

| Task | Work | After | Accepted when |
|---|---|---|---|
| L1 | Prepare the trial: Homestacks manifests, separate library, separate download clients, rollback | V12, T04, P1, P2, P12 | The user approves the manifests |
| L2 | Run the trial on the user's cluster, with the user. NZBFast deletion starts off and is turned on once imports are correct | L1 | Movie and TV automation work; locked and unresolved downloads are counted; a public tracker works through a proxy; timings with a realistic library are recorded |
| L3 | Fix what the trial finds | L2 | Each finding is fixed or deferred by the user |
| L4 | P1 exit check | All above | Every P1 exit criterion in the [roadmap](spec/14-roadmap.md) has linked evidence |

Applying anything to the cluster needs the user's approval at that point.

## After P1

**Before the first public release:** legal review (RDM-020), licence scan (RDM-024), attribution, signing, first stable release, API compatibility enforced from it.

**Follow-ups to P1, in proposed order:**
1. TheXEM, after a reliability check; then anime and scene-numbered series.
2. Device and session revocation; e-mail password reset; custom roles.
3. IRC for TV; IRC definition updates; live checks of private tracker drivers.
4. Tags and automatic tagging; movie collections; more import list types.
5. Custom indexer definitions; log viewer.
6. Desktop app, packages with `ffprobe`, and service installers. The desktop database is decided first.

**P2 work packages:**

| Package | Work | Depends on |
|---|---|---|
| H1 | Several replicas, worker pools, node-safe IRC grabs | P1 exit |
| H2 | Several NZBFast instances, including what happens when one fails | H1 |
| H3 | Rolling upgrade from a real earlier build; failover tests | H1 |
| H4 | Live updates for Requesters, limited to their own requests | P1 exit |
| S1 | Subtitle profiles, wanted list and search | P1 exit |
| S2 | First group of subtitle providers as plug-ins | S1 |
| S3 | Subtitle scoring, sync and upgrades | S2 |
| U1 | Decide the profile schema route for music (RDM-009) | – |
| U2 | Music kind and MusicBrainz metadata | P1 exit |
| U3 | Music identification, import and tags | U2 |
| U4 | Audio quality, starter profiles and Gazelle indexers | U1, U2 |

**P3 work packages:**

| Package | Work | Depends on |
|---|---|---|
| B1 | Book kind, with e-book and audiobook slots, and its metadata sources | P2 exit |
| B2 | Book identification, import, profiles and MyAnonamouse | B1 |
| C1 | Comic kind and ComicVine metadata | P2 exit |
| C2 | Comic import, transforms and profiles | C1 |
| C3 | Direct-download module for comics | C1 |

## Risks

- **Merge approval is the main brake.** Stage 2 is eight dependent merges, each waiting for `Check` and for approval.
- **T07 may change stages 2 to 6.** If the contract finds a better split, this plan is updated before R1 starts.
- **T09 may add P1 work.** The known list of gaps may be incomplete.
- **The restructure makes old branches hard to merge.** Stage 1 tasks that touch `internal/app` (T01, T03) must merge first.
