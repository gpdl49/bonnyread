# Bonnyread delivery plan

This plan covers P1 delivery and the work packages for P2 and P3. It follows the [architecture review](reviews/2026-12-27-architecture-review.md) and [D34–D43](decisions.md).

## How the work runs

- **Agents.** GPT-6.2-Sol through Codex on the Mac mini, one thread and one worktree per task. The coordinating thread writes the briefs, reviews each pull request, owns this plan and resolves conflicts between tasks.
- **Definition of done.** A pull request with tests for the new behaviour, spec status notes updated, and a completed, passing `Check`. A cancelled run does not count (D42).
- **Merging.** The user gave standing approval on 2026-12-29 for this plan's pull requests in `gpdl49/bonnyread`. The coordinator merges one after reviewing it and once `Check` has passed on its latest commit; a docs-only change that does not trigger `Check` needs only the review. Tags, releases, repository settings, posts to other projects and cluster changes still need the user's approval each time. A task starts only when everything in its *After* column is merged, except that a brief may name a branch to build on.
- **File ownership.** A task edits only the files it owns. If it needs another file, it reports the change to the coordinator. Generated files (`internal/platform/store/ent`, `internal/api/gen`, `web/src/lib/schema.d.ts`) are regenerated and never merged by hand.
- **Shared files.** Tasks may prepare migrations and OpenAPI changes in parallel. The coordinator merges changes to these shared files one at a time and regenerates the affected outputs after integration. Tasks are marked **S** (schema) and **A** (API).
- **Paths.** The [restructure inventory](design/restructure.md#package-inventory) maps old paths to their current packages.

## Progress

Implementation status covers the integrated P1 automation stack through [#538](https://github.com/gpdl49/bonnyread/pull/538), including the E1.11 fixture [#532](https://github.com/gpdl49/bonnyread/pull/532). Merge and Check status are tracked on each pull request.

- **Stage 1:** finished. T01 [#388](https://github.com/gpdl49/bonnyread/pull/388), T02 [#391](https://github.com/gpdl49/bonnyread/pull/391), T03 [#393](https://github.com/gpdl49/bonnyread/pull/393), T04 [#390](https://github.com/gpdl49/bonnyread/pull/390), T05 [#389](https://github.com/gpdl49/bonnyread/pull/389) and [#403](https://github.com/gpdl49/bonnyread/pull/403), T06 [#395](https://github.com/gpdl49/bonnyread/pull/395) with fixes in [#399](https://github.com/gpdl49/bonnyread/pull/399), T07 [#394](https://github.com/gpdl49/bonnyread/pull/394), T08 [#392](https://github.com/gpdl49/bonnyread/pull/392), T09 [#396](https://github.com/gpdl49/bonnyread/pull/396).
- **Stage 2:** complete. R1 finished: R1a [#401](https://github.com/gpdl49/bonnyread/pull/401), R1b [#405](https://github.com/gpdl49/bonnyread/pull/405) and [#406](https://github.com/gpdl49/bonnyread/pull/406), R1c [#408](https://github.com/gpdl49/bonnyread/pull/408) and [#409](https://github.com/gpdl49/bonnyread/pull/409). R2 finished: R2a [#412](https://github.com/gpdl49/bonnyread/pull/412), [#413](https://github.com/gpdl49/bonnyread/pull/413) and [#414](https://github.com/gpdl49/bonnyread/pull/414), R2b [#416](https://github.com/gpdl49/bonnyread/pull/416). R3a merged: [#418](https://github.com/gpdl49/bonnyread/pull/418), [#419](https://github.com/gpdl49/bonnyread/pull/419), [#420](https://github.com/gpdl49/bonnyread/pull/420) and [#421](https://github.com/gpdl49/bonnyread/pull/421). R3b merged: [#422](https://github.com/gpdl49/bonnyread/pull/422), [#423](https://github.com/gpdl49/bonnyread/pull/423) and [#424](https://github.com/gpdl49/bonnyread/pull/424). R4 finished: R4a [#427](https://github.com/gpdl49/bonnyread/pull/427), [#428](https://github.com/gpdl49/bonnyread/pull/428) and [#429](https://github.com/gpdl49/bonnyread/pull/429), R4b [#430](https://github.com/gpdl49/bonnyread/pull/430), [#431](https://github.com/gpdl49/bonnyread/pull/431) and [#432](https://github.com/gpdl49/bonnyread/pull/432). R5a merged: [#433](https://github.com/gpdl49/bonnyread/pull/433), [#436](https://github.com/gpdl49/bonnyread/pull/436), [#439](https://github.com/gpdl49/bonnyread/pull/439) and [#440](https://github.com/gpdl49/bonnyread/pull/440). R5b merged: [#442](https://github.com/gpdl49/bonnyread/pull/442), [#443](https://github.com/gpdl49/bonnyread/pull/443) and [#445](https://github.com/gpdl49/bonnyread/pull/445). R6a merged: [#451](https://github.com/gpdl49/bonnyread/pull/451), [#452](https://github.com/gpdl49/bonnyread/pull/452) and [#453](https://github.com/gpdl49/bonnyread/pull/453). R6b merged: [#460](https://github.com/gpdl49/bonnyread/pull/460), [#461](https://github.com/gpdl49/bonnyread/pull/461) and [#463](https://github.com/gpdl49/bonnyread/pull/463). R6c merged: [#465](https://github.com/gpdl49/bonnyread/pull/465), [#466](https://github.com/gpdl49/bonnyread/pull/466) and [#467](https://github.com/gpdl49/bonnyread/pull/467). R6 is finished. R7a merged: [#469](https://github.com/gpdl49/bonnyread/pull/469), [#470](https://github.com/gpdl49/bonnyread/pull/470) and [#471](https://github.com/gpdl49/bonnyread/pull/471). R7b finished: [#476](https://github.com/gpdl49/bonnyread/pull/476), [#478](https://github.com/gpdl49/bonnyread/pull/478), [#479](https://github.com/gpdl49/bonnyread/pull/479) and [#480](https://github.com/gpdl49/bonnyread/pull/480). R8a finished: [#481](https://github.com/gpdl49/bonnyread/pull/481). R8b finished: [#484](https://github.com/gpdl49/bonnyread/pull/484), [#485](https://github.com/gpdl49/bonnyread/pull/485) and [#488](https://github.com/gpdl49/bonnyread/pull/488). R8c finished: [#490](https://github.com/gpdl49/bonnyread/pull/490), [#492](https://github.com/gpdl49/bonnyread/pull/492), [#493](https://github.com/gpdl49/bonnyread/pull/493), [#494](https://github.com/gpdl49/bonnyread/pull/494). R8d finished: [#495](https://github.com/gpdl49/bonnyread/pull/495), [#496](https://github.com/gpdl49/bonnyread/pull/496), [#497](https://github.com/gpdl49/bonnyread/pull/497), [#498](https://github.com/gpdl49/bonnyread/pull/498), [#499](https://github.com/gpdl49/bonnyread/pull/499).
- **Stage 3:** Implemented V7 [#505](https://github.com/gpdl49/bonnyread/pull/505), V5 [#513](https://github.com/gpdl49/bonnyread/pull/513), V1b driver and API [#508](https://github.com/gpdl49/bonnyread/pull/508) and web [#530](https://github.com/gpdl49/bonnyread/pull/530), V4 [#512](https://github.com/gpdl49/bonnyread/pull/512), V1a [#515](https://github.com/gpdl49/bonnyread/pull/515), V2 [#519](https://github.com/gpdl49/bonnyread/pull/519), V6 [#520](https://github.com/gpdl49/bonnyread/pull/520), V3 [#524](https://github.com/gpdl49/bonnyread/pull/524), V8 [#523](https://github.com/gpdl49/bonnyread/pull/523). Implemented V1c [#527](https://github.com/gpdl49/bonnyread/pull/527), V9 [#528](https://github.com/gpdl49/bonnyread/pull/528) and V11 [#529](https://github.com/gpdl49/bonnyread/pull/529). V10 [#533](https://github.com/gpdl49/bonnyread/pull/533) and V12 [#532](https://github.com/gpdl49/bonnyread/pull/532) are implemented.
- **Stage 4:** Implemented M1 [#510](https://github.com/gpdl49/bonnyread/pull/510), M2 [#518](https://github.com/gpdl49/bonnyread/pull/518), M3 [#525](https://github.com/gpdl49/bonnyread/pull/525).
- **Stage 5:** G3 [#516](https://github.com/gpdl49/bonnyread/pull/516) and G1 [#521](https://github.com/gpdl49/bonnyread/pull/521) implemented. G2 [#526](https://github.com/gpdl49/bonnyread/pull/526) implements deliberate deletion and title cleanup. Single-file deletion and auto-unmonitor on delete are API-only. P9 [#397](https://github.com/gpdl49/bonnyread/pull/397), P11 [#398](https://github.com/gpdl49/bonnyread/pull/398) and P12 [#404](https://github.com/gpdl49/bonnyread/pull/404) merged. The Dictionarry v2 comparison that replaces P11's v1 cases is merged [#410](https://github.com/gpdl49/bonnyread/pull/410). P1 [#437](https://github.com/gpdl49/bonnyread/pull/437), P8 [#435](https://github.com/gpdl49/bonnyread/pull/435) and G5 [#438](https://github.com/gpdl49/bonnyread/pull/438) merged. P2 [#444](https://github.com/gpdl49/bonnyread/pull/444) and P3 [#449](https://github.com/gpdl49/bonnyread/pull/449) merged. P4 [#455](https://github.com/gpdl49/bonnyread/pull/455), P5 [#456](https://github.com/gpdl49/bonnyread/pull/456), G6 [#448](https://github.com/gpdl49/bonnyread/pull/448) and G9 [#462](https://github.com/gpdl49/bonnyread/pull/462) merged. G4 [#477](https://github.com/gpdl49/bonnyread/pull/477) (with [#475](https://github.com/gpdl49/bonnyread/pull/475)), G7 [#474](https://github.com/gpdl49/bonnyread/pull/474) and G8 [#472](https://github.com/gpdl49/bonnyread/pull/472) merged. P7 [#482](https://github.com/gpdl49/bonnyread/pull/482) merged. P6 [#486](https://github.com/gpdl49/bonnyread/pull/486) merged.
- **Stage 6:** L1 is next. L2–L4 follow with the supervised trial, its fixes and the P1 exit check.
- **CI:** `Check` runs its Go tests in parallel shards [#400](https://github.com/gpdl49/bonnyread/pull/400). The Dictionarry comparison repeats a request after a regex timeout [#441](https://github.com/gpdl49/bonnyread/pull/441). The NZBFast qualification can be started by hand [#457](https://github.com/gpdl49/bonnyread/pull/457).

## Stage 1: Start now

These tasks do not depend on each other's files.

| Task | Work | Owns | After | Accepted when |
|---|---|---|---|---|
| T01 | Fix `TestClientActionFinalFailure` | `internal/app/download_client_actions*`, seeding test harness | – | Root cause is shown; the test passes repeatedly under `-race`; `Check` is green |
| T02 | Carry D34–D42 into the area specifications and designs | `docs/spec/00`–`13`, `docs/design/`, other current docs | – | No current requirement contradicts D34–D42; removed requirements keep their IDs, marked withdrawn |
| T03 **S A** | Remove adult content (D34) | Every non-docs file that names it; new migrations for both databases | – | No adult kind or access setting in schema, API or UI; the TMDb adult filter and its tests remain; a populated database upgrades |
| T04 | Helm chart: PostgreSQL default and bundled NZBFast (D35, D39) | `charts/`, `scripts/check-chart`, `chart.yaml` workflow | – | Install and upgrade tests pass on a throwaway cluster with both bundled; an external instance of each still works; both processes can read and write the shared files |
| T05 | NZBFast version range and Renovate (D39) | `internal/domain/downloads/nzbfast/`, `scripts/qualify-nzbfast.py`, a qualification workflow, Renovate configuration | – | Tested versions are accepted; a newer one warns; an older one and unsafe settings block; an update pull request runs qualification |
| T06 | Evaluate torrent client libraries (D40) | `spike/torrentclients/` | – | A report per client against D40's criteria, from real clients in containers, with a recommendation |
| T07 | Restructure contract (D37) | `docs/design/restructure.md` | – | Every package and every `internal/app` file has a target; the steps are ordered, each can be merged alone; the parser interface and the registrar are specified |
| T08 | Templated selectors in the Cardigann engine (D38) | `internal/domain/acquisition/cardigann/` | – | The 45 definitions blocked by templated selectors, `1337x` among them, leave the expected-failures list or have another stated cause |
| T09 | Audit P1 coverage | `docs/audit/p1-coverage.md` | – | Every P1 **MUST** is marked built, covered by a task here, moved by a decision, or a gap |

T09's gaps are assigned in [P1 gaps from the coverage audit](#p1-gaps-from-the-coverage-audit).

## Stage 2: Restructure

One task at a time changes `internal/app`. The [restructure contract](design/restructure.md#delivery-sequence) splits each row into substeps (R1a, R1b and so on) with their own gates. No step changes behaviour, and no feature task that touches `internal/app` is open during it.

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
| V8 | Packs | Startup import recovery and download policies for packs | V7, G3 | A restart at each import step recovers without a duplicate or lost file |
| V9 ([#528](https://github.com/gpdl49/bonnyread/pull/528)) | Packs | Notifications and media server refresh for packs | V8 | Grab, block and import each notify once; the server refreshes after import |
| V10 ([#533](https://github.com/gpdl49/bonnyread/pull/533)) | Packs | Pack upgrades and automatic redownload | V6, V9 | A full Usenet season pack upgrades only improving episodes; a range must improve all its episodes. Pack failure can queue a search for still-wanted targets (`TestTVPackKeepsNonGainFiles`, `TestTVPackFailureQueuesOnlyWantedGains`) |
| V11 **S** ([#529](https://github.com/gpdl49/bonnyread/pull/529)) | Upgrade | Supersede a running download, for movies and TV (OPN-009, OPN-106) | V6 | Only the affected target is superseded; a private torrent is kept. A running pack cannot be split and a published blackhole torrent cannot be replaced |
| V12 ([#532](https://github.com/gpdl49/bonnyread/pull/532)) | – | End-to-end fixture for exit criterion E1.11 | V3, V4, V10, V11 | `TestTVAutomationE111` covers standard and daily episodes on Usenet and public torrent, plus a Usenet season pack and its upgrade |
| V13 ([#535](https://github.com/gpdl49/bonnyread/pull/535)) | – | One extra search address per tracker definition (D44) | V4 | The pinned The Pirate Bay and YTS definitions search through the indexer's proxy; cookies and credentials never reach the extra address; any other host is still refused |
| V14 ([#537](https://github.com/gpdl49/bonnyread/pull/537)) | Packs | Season packs from torrents (D45) | V10 | A torrent season pack is grabbed, imported, upgraded and redownloaded like a Usenet pack, on both databases; the torrent keeps seeding until its obligation is met |
| V15 **A** ([#536](https://github.com/gpdl49/bonnyread/pull/536)) | Identity | Session cookie names and persistent plain HTTP warning (IAM-052) | R8 | HTTPS, loopback and LAN HTTP select their specified cookies, and the browser shows the warning only for the fallback mode |

## Stage 4: Movies and renaming

| Task | Work | After | Accepted when |
|---|---|---|---|
| M1 **S** | Movie metadata refresh, driven by TMDb changes with an age limit | R8 | A changed movie updates without a user action; an unchanged one costs no full fetch |
| M2 **S A** | Movie release dates and minimum availability | M1 | An unreleased movie is not searched until its chosen availability |
| M3 ([#525](https://github.com/gpdl49/bonnyread/pull/525)) | Automatic rename after a metadata change (D41) | M1 | Only affected titles are renamed; seeding files are skipped; the media server refreshes; an open stream continues on Linux |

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
| P10 | _Dropped (2026-12-29)._ D40's evaluation keeps Bonnyread's own torrent clients. Its fixes are in [#399](https://github.com/gpdl49/bonnyread/pull/399) | – | – |
| P11 | Custom-format disagreements (E1.3). On 2026-12-29 the user replaced the unmaintained v1 cases with a comparison against Profilarr v2 on Dictionarry v2 ([#410](https://github.com/gpdl49/bonnyread/pull/410)) | – | Every v2 pattern compiles; each difference from Profilarr v2 is fixed or has a verified explanation; nothing is reported upstream |
| P12 | Operator guide: install, upgrade, PostgreSQL backup and restore | T04 | The steps are run as written on a throwaway cluster |

## P1 gaps from the coverage audit

The [coverage audit](audit/p1-coverage.md) found P1 requirements that no task covered. The user approved this split on 2026-12-29: eight new tasks, smaller gaps added to existing tasks, and the rest after P1.

### New tasks

| Task | Work | Requirements | After | Accepted when |
|---|---|---|---|---|
| G1 **S** ([#521](https://github.com/gpdl49/bonnyread/pull/521)) | Keep titles and files correct when TVDB or TMDb merges or deletes an entry | MET-056–062, DOM-029, DOM-032, DOM-034–037 | M1 | A merge or renumbering keeps files, monitoring and requests on the surviving title; an upstream deletion never removes a title that has files; both are tested for movies and TV |
| G2 **S** ([#526](https://github.com/gpdl49/bonnyread/pull/526)) | Do not download a file again after the user deletes it on purpose; clean up what a deleted title leaves behind | DOM-055, DOM-081, DOM-083, DOM-085, PLT-007 | R8 | A deliberate deletion triggers no search until the user asks; a file lost for another reason stays wanted; deleting a title leaves no stray request, follow or seeding record; every foreign key states its delete action |
| G3 **S** | One recovery method for every import that replaces or deletes a file | ARC-044, ARC-048, IMP-041, IMP-042, IMP-044, IMP-045, IMP-071 | R8 | Movies, episodes and packs use the same journal; a crash at each step loses and duplicates nothing; no slow file work runs inside a database transaction; a file that is still seeding is never modified; with NZBFast removal turned off, an import leaves the completed source in place |
| G4 **S** | Tie each queued action to the download client it was created for. Also fix two bugs found in R7a: path mappings hide stop, reannounce and skip files, and a failed import-job lookup can crash | DLD-003, DLD-009, DLD-119 | R7a | If the client's settings change while an action is queued, the action is not sent to the new client and the user sees why |
| G5 | Let running imports finish when Kubernetes restarts the pod | PLT-026 | R4 | On shutdown, no new job starts and running ones get the specified time to finish; one that does not finish resumes correctly after the restart; the chart's grace period matches |
| G6 | Same proxy and TLS rules for NZBFast, OIDC and media server sign-in | PLT-117, PLT-120, ARC-068, OVR-017 | R5 | With direct access blocked, each works through the configured proxy; custom certificate authorities apply; errors contain no secrets |
| G7 | Do not treat a network outage as a failed download | DLD-053 | R7a | During an outage, stall and failure timers pause and nothing is removed or blocklisted; they continue afterwards |
| G8 | Make cleanup of stray downloads work with NZBFast | DLD-106 | R7a, T05 | With NZBFast configured, stray data is found and quarantined; data of a known, unresolved or externally added download is never touched |
| G9 **A** **S** | Choose which kinds of request use the default proxy; trackers only by default (D43) | PLT-121, ACQ-116 | G6, R6a, P5 | Each kind uses the proxy only when it is selected; a proxy set on an indexer always applies; an existing default proxy becomes trackers-only |

G3 comes before V8, so pack recovery is built once. G1–G9 must be merged before the live trial.

### Added to existing tasks

These are extra acceptance conditions. The audit describes each requirement.

| Task | Also covers | Requirements |
|---|---|---|
| V1 | Indexer capabilities, paging and failure types; grabs held while a client or budget is unavailable; one reservation rule for all grab sources; language facts; default TV delay profile; seeding obligations saved with each grab | ACQ-007, ACQ-017–019, ACQ-111–113, DLD-011, DLD-012, EVL-029, EVL-077, EVL-093, EVL-096, PRF-069, PRF-070, PRF-073, PRF-087 |
| V2 | Detect and report a gap in an RSS feed; monitored specials; propers | ACQ-097, ACQ-098, ACQ-100, ACQ-161, DOM-054, EVL-070 |
| V4 | Unsupported sign-in methods are named before selection; removing a tracker cleans up its sessions and queued work | ACQ-121, ACQ-162 |
| V4, V12 | Fixtures for each supported public definition, or a stated reason why it has none | ACQ-035 |
| V5 | Proxy route of each tracker driver | ACQ-114–116 |
| V8 | Policy clocks survive a restart. NZBFast cleanup verifies every recorded pack placement before deleting source data (`TestNZBFastPackCleanupVerifiesPlacements`, DLD-104) | DLD-002 |
| V9 | Notifications give the reason for a block | DLD-088 |
| V11 | Replace eligible running downloads per target and keep remaining targets active | DLD-016, DLD-047, DLD-095, EVL-067, EVL-092–094 |
| V10 | Upgrade only safe gains and request redownload per still-wanted target | EVL-063, EVL-066, EVL-071, EVL-072, EVL-092, EVL-094, DLD-047, DLD-050, DLD-055, DLD-089–091, IMP-032, IMP-041–047 |
| M1 | TMDb age limit on stored fields and images; not-found responses; expired keys are reported; interactive searches keep their share of the quota | DOM-011, MET-003, MET-065–067, MET-069, MET-082, MET-091 |
| P3 | Audit of denied and destructive actions | IAM-091 |
| P6 | Health alerts for missing tools and blocked cleanup | ARC-056, PLT-094 |
| P7 | Consistent classification of client errors | OVR-012 |
| P12 | Restore, then resume downloads and imports; mount, permission and free-space checks for each transfer mode; chart upgrades keep settings made in the app | ARC-058, DEP-064, DEP-071, DEP-073, DLD-025, IMP-056 |
| L1 | Sign-in behind the cluster's ingress and TLS; a CloudNativePG volume snapshot backup and restore, if the cluster's storage supports it | IAM-052 |
| L4 | Evidence for the umbrella requirements | OVR-007, RDM-005, RDM-007 |

### After P1

Every other gap in the audit moves after P1. That includes these, which the audit had proposed for P1: checks against stale edits (API-035, API-036), safe repetition of every `POST` (API-040, API-041, API-045), and full job history (PLT-039, PLT-042–045).

## Stage 6: Live trial and P1 exit

| Task | Work | After | Accepted when |
|---|---|---|---|
| L1 | Prepare the trial: Homestacks manifests, separate library, separate download clients, rollback | V12, T04, P1, P2, P12, G1–G9 | The user approves the manifests |
| X1 | Bundle an optional authenticated tracker proxy and optional Tailscale exit node for qBittorrent (D46) | #538 | A proxy-only release can serve Bonnyread over the tailnet. Disposable chart tests verify authentication, destination refusals, the cluster Web API and fail-closed torrent networking. |
| L2 | Run the trial on the user's cluster, with the user. NZBFast deletion starts off and is turned on once imports are correct | L1, V13, V14 | Movie and TV automation work; locked and unresolved downloads are counted; a public tracker works through a proxy; timings with a realistic library are recorded |
| L3 | Fix what the trial finds | L2 | Each finding is fixed or deferred by the user |
| L4 | P1 exit check | All above | Every P1 exit criterion in the [roadmap](spec/14-roadmap.md) has linked evidence |

Applying anything to the cluster needs the user's approval at that point.

## After P1

**Before the first public release:** a full build of the native packages with project keys, legal review (RDM-020), licence scan (RDM-024), attribution, signing, first stable release, API compatibility enforced from it.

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
| H5 | Requesters set up their own notification connections | P1 exit |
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

## Open product questions

None. D44 and D45 answered the last two on 2026-12-31.
