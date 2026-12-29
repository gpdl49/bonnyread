# Bonnyread project plan

> **Remaining work (2026-12-29):** see the [delivery plan](delivery-plan.md). D34–D42 in the [decision log](decisions.md) change parts of what follows.

> **Status (2026-12-27).** Stages 1 and 2 are complete, and stage 3 is under way. The first live workflow was built and qualified locally; the Centerpoint rollout has not been activated. Library adoption, the Radarr/Sonarr settings preview and TV acquisition followed. P1 is not complete: the [roadmap](spec/14-roadmap.md) RDM-007 status notes list what each exit criterion still needs, and D30–D33 in the [decision log](decisions.md) are the latest planning decisions. The sections below record the plan as approved on 2026-12-12.

Bonnyread will bring media management and the surrounding automation into one application. The first live milestone is basic use on the user's Homestacks clusters. The broader replacement scope stays on the roadmap and can span later plans.

## Confirmed direction

- Bonnyread controls external download engines. **NZBFast is the sole Usenet client.** D21 and the downloads specification record that scope. The audit records the technical constraints for integrating the first live version.
- Homestacks is the first live test bed. Its GitOps repository is the source for deployment constraints. Start with a single Bonnyread replica unless Homestacks requirements call for a different topology. Decide HA and wider packaging milestones after the audit.
- Explore reading configuration directly from running instances of the apps Bonnyread replaces. Scope the settings that can be mapped and previewed, and flag settings that need manual setup. Reindex existing library files into Bonnyread. Live migration of application databases, history, and in-flight downloads is out of scope.
- The approved stack is a Go core, a static SvelteKit client built with Vite 8 and Rolldown, and River for durable jobs. Bonnyread-owned schema migrations and River migrations have separate owners and run through the same deployment gate.
- The first live milestone is one movie and one slot on Centerpoint, with a single Bonnyread replica, a dedicated NZBFast v1.11.0 instance, manual setup and controlled fixtures. Verify recovery across restarts, one correct import and in-place reindexing of existing fixture files. Real-library read-only reindexing and Radarr/Sonarr configuration preview follow in the next increment. See the [audit](audit/findings.md) for acceptance criteria.

## 1. Audit the existing work

The next thread owns this audit. Read the existing analysis, verification reports, decisions, designs, requirements, and open items. Start from the [README](../README.md) and [specification conventions](spec/CONVENTIONS.md). Record the Bonnyread commit, staged and unstaged changes, relevant untracked documents, and reference submodule revisions. Include the in-progress NZBFast work in the baseline. Verify significant claims against dated upstream evidence and record the observed version or commit. Keep the baseline reproducible while checking current upstream behavior.

Build a capability matrix across the reference apps. For each material gap or contradiction, record the evidence, affected decision and requirement IDs, product impact, and proposed disposition. Cover user-visible behavior, interoperability, maintenance status, and licensing or service terms that affect the design. Reconcile approved decisions, proposals, and unresolved defaults across the existing documents.

After the lead thread's first pass, give smaller-model subthreads specific claims to verify and research gaps to close. Include a Homestacks subthread to inspect the GitOps repo and identify workload conventions, storage and path-sharing constraints, downloader topology, network and secret configuration, observability, and a suitable test environment and rollback path. This exploration is read-only.

Give the consolidated findings to an independent reviewer on a different provider, preferably Opus 5.5 through Claude Code. Ask it to challenge consequential conclusions, find missing evidence and cross-spec conflicts, and identify assumptions that need a prototype. Bring the findings, options, and recommended decisions to the user. Update the decision log and the affected requirements once those decisions are made.

## 2. Produce and review the design contract

After the decision review and the [framework and runtime review](audit/framework-runtime-2026.md), start a Claude Code subthread using Fable 5.2 to draft the complete application design, with Opus 5.5 subagents as needed. Use the audited spec as input. Verify the named models and providers are available on the intended hosts before launching. Surface any substitutions.

The design must cover the full agreed product scope and give implementation threads a shared, versioned contract. Specify package boundaries and ownership, API and event schemas, persistence and migration ownership, state transitions, error handling, retry and idempotency behavior, and the deployment assumptions. Include examples and runnable contract fixtures for normal operation and failure recovery. Assign one owner per shared contract and one integration owner.

Have Codex 6.2-Sol review the design against the audited requirements. Check whether teams on opposite sides of each interface can implement and test independently. Surface gaps and decisions to the user. Resolve the findings before assigning dependent implementation work.

## 3. Build and roll out in increments

Start the implementation thread with the [handoff prompt](implementation-handoff.md).

For the first live slice, monitor a movie, find and evaluate a release, submit it to NZBFast, and reconcile and import it after a restart. Validate the storage layout and basic operations using controlled test data. Review the GitOps deployment and rollback path before applying changes to a live cluster.

Land the shared contracts, fixtures, and CI entry points before dependent work starts. Divide the design into work packages with owned paths, dependencies, acceptance tests, and an integration order. Spread independent packages across machines and providers, including Cursor, Codex, and Claude Code. Have each implementation lead handle the difficult parts and delegate bounded tasks to lighter models. Ship tests with the code and run the common checks in CI before integrating each package.

Use the Homestacks rollout to verify basic operation and feed findings back into the spec. Schedule configuration import coverage and the remaining capabilities against the agreed roadmap, with each increment carrying its own acceptance criteria.
