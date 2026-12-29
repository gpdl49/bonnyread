# Prompt for the new Bonnyread implementation thread

> **Historical (status 2026-12-27).** This prompt started the first live milestone. The workflow was built and qualified locally on 2026-12-12; the Centerpoint rollout was not activated. Later work is tracked in the [roadmap](spec/14-roadmap.md) and the [decision log](decisions.md). Do not use this file as a current task list.

Use the existing Bonnyread project checkout as the starting environment. The plan, audit, decision amendments, handoff and NZBFast work are in its working tree. Verify those files are present before using a fresh worktree. Retain the existing reference revisions and preserve unrelated edits when preparing commits.

## Objective

Implement and roll out Bonnyread's first live movie workflow on Homestacks Centerpoint. The approved scope is one movie, one slot, one Bonnyread replica, one dedicated NZBFast v1.11.0 instance, manual setup, and controlled movie metadata, Newznab and NNTP fixtures. Keep this milestone separate from the full P1 exit criteria.

Use [project-plan.md](project-plan.md), [the audited findings](audit/findings.md), [the Homestacks constraints](audit/homestacks.md), [D21 and D22](decisions.md), and [the normative spec](spec/CONVENTIONS.md). The 2026 stack review is supporting evidence. Apply the confirmed decisions in preference to older alternatives in the analysis and design documents.

## Approved implementation choices

- Go is the service runtime. Keep the public API spec-first and embed a static SvelteKit client built with Vite 8 and Rolldown. Use Node LTS for builds. Start with the browser UI and defer desktop and mobile packaging.
- Use River on the same database as the application. On single-node Centerpoint use file-backed SQLite on local persistent storage with `modernc.org/sqlite` and River's SQLite driver. Use ent and Atlas for Bonnyread-owned tables. Coordinate their migrations with River's under one deployment gate. Keep PostgreSQL as the HA design target.
- Verify actual transaction sharing before implementing dependent jobs. Commit domain writes, durable events, follow-up enqueue and job completion together where they form one result. Preserve per-subject concurrency and reject stale attempts, including after a timeout, cancellation, recovery or process restart. River's SQLite support is experimental. Pin and qualify the actual version.
- NZBFast is the sole Usenet downloader. Use the deployed v1.11.0 native HTTP contract as the fixture target. Retain an explicit unresolved submission state for a lost reply or a vanished acknowledgement. Exact marker matches associate jobs. They do not authorize a second add when the outcome remains unknown. Treat same-Download duplicate holds as a separate case from two downloads sharing a release.

## Work to complete

1. Read the existing requirements, then land the first-slice contracts, fixtures and CI entry points before opening dependent work. Resolve the parser and spec-first API spikes under RDM-004, RDM-013 and RDM-014 or record their documented fallbacks. The [API research result](audit/framework-runtime-2026.md#local-api-result) already demonstrates generated OpenAPI 3.1 handlers and localhost SSE streaming. Verify request validation, TypeScript generation and replay through the target proxy before closing the API spike.
2. Demonstrate authenticated setup and monitoring of one movie. Search the fixture Newznab indexer, evaluate releases against an original local profile, and show why a candidate was accepted or rejected. Submit the chosen NZB to the isolated NZBFast and prove the real adapter flow with synthetic NNTP media.
3. Prove the failure paths. Restart Bonnyread during submission and import, simulate a lost add response, and qualify an acknowledged NZBFast add that disappears on restart. Exercise duplicate holds, incomplete and locked jobs, missing history fields, move-pending states and path containment. Import only after the verified history predicate passes. Journal filesystem effects and prove one correct library placement after replay. Disable automatic cleanup in this first slice.
4. Reindex pre-existing synthetic movie files in place while leaving media and sidecars untouched. Keep production downloader paths outside scan scope and give the test instance dedicated writable paths and separate credentials. Real-library read-only reindexing and Radarr/Sonarr settings preview belong to the next increment. Live app databases, history and in-flight download migration are outside scope.
5. Run the common checks and focused integration tests. Prove local SQLite lock, restart, remount and backup/restore behavior, and verify actual filesystem ownership and the supported placement method. Use CI for image and GitOps changes. Review and exercise the rollback path with the isolated workload. Report actual rollout evidence separately from local tests and manifest validation.

Follow the plan's contract and review sequence. When independent work is needed, create subthreads on the authorized Worker Pool machines `centerpoint-dev`, `emancipator-dev`, and `indomitable-dev` with clear file ownership and tests. The user authorized Bonnyread merges, direct or through PRs, and the Homestacks PRs and rollout needed for this Bonnyread milestone, subject to CI. Confirm every exact change and deployment outcome in the handoff.

## Local implementation result

The local app includes the embedded browser client, generated OpenAPI handlers
and types, Owner bootstrap and cookie sign-in, the River and ent/Atlas workflow,
and the isolated providers. The [qualification record](audit/first-live-qualification.md)
lists the runtime, proxy, filesystem, SQLite, browser and manifest checks and
their evidence levels. The [README](../README.md) has build and reproduction
commands.

The milestone stays local at the user's direction. The Centerpoint package is a
validated inactive patch. The initial contract PR contains the baseline,
contracts and synthetic providers. Its checks ran on that revision.
