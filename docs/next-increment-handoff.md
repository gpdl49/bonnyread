# Prompt for the next Bonnyread thread

> **Historical (status 2026-12-27).** This prompt started the library-adoption and settings-preview increment. Both are in the code (`internal/domain/library/adoption`, `internal/domain/settingspreview`), and TV acquisition, which it lists as outside its scope, has since been built. Later work is tracked in the [roadmap](spec/14-roadmap.md) and the [decision log](decisions.md). Do not use this file as a current task list.

Implement Bonnyread’s next increment locally. Add read-only adoption of existing
movie libraries and a Radarr/Sonarr settings preview. Use the existing Bonnyread
checkout. Verify that local commit `d65a03d` is in its history before creating
worktrees, since the completed application lives on the local branch. Preserve
the four pre-existing edits under `docs/analysis/` and the reference gitlinks.
Provide worker checkouts with the verified input revision through authorized
local or BB artifacts as needed.

Read the [first milestone handoff](implementation-handoff.md), the
[qualification record](audit/first-live-qualification.md), the
[project plan](project-plan.md), and decisions D21 and D22 in the
[decision log](decisions.md). Use [IMP-084–086](spec/06-import.md) for existing
library adoption, IAM-004 and IAM-006 for connection and secret handling, and
the [audit findings](audit/findings.md) for the settings-preview boundary.

## Root thread and subscriptions

The root thread must use **all three of Codex, Claude Code, and Cursor** for
independent work so the workload is spread across subscriptions. Verify provider
and model availability on the authorized Worker Pool machines
`centerpoint-dev`, `emancipator-dev`, and `indomitable-dev`. Assign a distinct
package to each provider. A suggested split is Codex for library discovery and
adoption, Claude Code for Radarr/Sonarr adapters and mapping fixtures, and Cursor
for the browser workflows and browser tests. Adapt the mapping to availability.
If a provider is unavailable, identify the specific blocker, try an eligible
worker, and keep independent work moving on the available providers.

The root owns the versioned OpenAPI and event contracts, shared schemas,
integration order and release verification. Land local contracts and fixtures
before parallel implementation. Give each worker explicit file ownership, an
input revision, acceptance tests, and a patch or commit handoff. Ask a provider
other than the implementation author to review path containment, secret handling,
and schema compatibility.

## Deliverables

1. **Existing library adoption.** Add an authenticated scan and review flow for
   configured read-only movie roots, using realistic local fixture libraries.
   Propose the item and slot, prefer exact external IDs from sidecars or
   embedded metadata, and require operator confirmation for ambiguous title-only
   matches. Adopt confirmed files in place into Bonnyread’s catalog. Keep their
   paths, bytes and timestamps intact. Register subtitles, NFO and images under
   IMP-086. Exclude downloader roots and aliases. Exercise symlinks, nested root
   overlap, unreadable files, duplicates and repeated scans. Use a real user
   library for verification only when an approved read-only mount is available.
2. **Radarr and Sonarr settings preview.** Use an explicitly configured origin,
   verified TLS where applicable, and an allowlist of read-only GET endpoints.
   Pin the versions represented by sanitized fixtures. Preview the initial
   mappings for root folders, naming/media management, quality and delay
   profiles, and supported connection references. Mark each field as mapped,
   manual or unsupported and preserve provenance. Mask secrets at ingestion
   and require re-entry for future use. Verify that credentials cannot appear
   in API results, user-facing errors, logs or saved preview artifacts. Exercise
   authentication errors, unsupported versions, partial failures and repeatable
   preview results.
3. **Integration and verification.** Keep the existing movie download flow and its
   recovery behavior working. Use additive ent/Atlas migrations where needed
   and preserve the River transaction and migration gate. Run the common Go,
   OpenAPI and browser checks, plus focused tests for the new workflows and the
   first-milestone regressions. Report fixture, real local, CI and deployment
   evidence separately.

Config apply, live app database or history migration, monitoring-state and
in-flight download migration, and a TV acquisition workflow are outside this
increment.

## Conditional Centerpoint test rollout

The user proposed **Vidur’s MacBook Pro** as the candidate NFS server on the
same LAN. Read-only preflight confirmed macOS has `/sbin/nfsd`, the service is
enabled and idle, and there is no `/etc/exports`. Qualify LAN reachability from
the actual eligible Centerpoint nodes. Identify their NFS client addresses and
propose one dedicated export with a bounded size and access limited to those
nodes. Use synthetic downloads and fixture media on this export. Keep SQLite on
the Centerpoint local RWO volume. Verify workload UID/GID mapping, directory
ownership, copy publication and sync, restart/remount and rollback. Coordinate
MacBook availability during the rehearsal.

Report the proposed export, exact client scope, image/credential dependencies
and CI checks before asking for approval to configure the MacBook and activate
the isolated GitOps draft. Continue local implementation while that rollout is
being qualified. Production media paths stay outside the test.
