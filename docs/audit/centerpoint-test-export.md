# Centerpoint synthetic media rehearsal

The candidate NFS server is Vidur’s MacBook Pro at LAN address
`192.168.88.205`. The Centerpoint node inventory reported these addresses on 2026-12-12.

| Node | Internal address | Scheduling |
| --- | --- | --- |
| `centerpoint` | `192.168.88.5` | Eligible |
| `centerpoint-pi5` | `192.168.88.7` | Dedicated NoSchedule taint |

A route lookup in the host-networked Flannel pod on `centerpoint` selected
`bond0` with source `192.168.88.5`. The MacBook replied to both ICMP probes.
NFS service and mount behavior still require the rehearsal.

## Proposed export

Use a dedicated, ownership-enabled APFS volume with a 2 GiB quota mounted at
`/Volumes/BonnyreadTest`. Export only that volume to
`192.168.88.5`. Schedule Bonnyread and its dedicated NZBFast on
`centerpoint` during the rehearsal so their mount traffic matches the
export ACL and their local RWO claims bind there.

Use TCP NFSv3 with a hard mount and the client’s reserved port. The
MacBook’s `nfsd(8)` documents the version 3 server and MOUNT RPC, so the
draft’s `nfsvers=4.1` needs qualification before use. Require the same
client scope for mountd and NFS in the host’s network policy. Verify the
MacBook’s address is stable and arrange an awake, plugged-in rehearsal
window with the owner.

Pre-create `downloads` and `library` with group 65534 and setgid
group-write permissions. Preserve effective client IDs for Bonnyread
(65532:65534) and NZBFast (65534:65534) with default root squashing.
Verify those IDs on the server with actual workload-created files. Mount a
separate `existing` directory containing fixture media read-only inside
the Bonnyread container and configure it as an adoption root. Keep SQLite
and NZBFast state on their isolated OpenEBS ZFS ReadWriteOnce claims.

## Image and credential dependencies

- Bonnyread and its fixture provider use the same CI-published immutable
  Bonnyread image digest. Confirm GHCR pull access for the isolated namespace.
- The draft pins the NZBFast 1.11.0 image digest and its Helm chart. Verify
  the final rendered image references and the pull path for each image.
- The draft’s SOPS-encrypted `bonnyread-first-live` Secret holds the
  isolated Newznab key, downloader key, owner password and NZBFast
  configuration. Generate rehearsal credentials for these services.
- Any settings-preview verification on Centerpoint depends on a dedicated
  fixture origin and corresponding credential. The first-live download
  rehearsal needs only the fixture provider and isolated downloader.
- Use a private route and verify its TLS certificate before browser sign-in.

## Verification and rollback

Gate activation on the Bonnyread Go, OpenAPI, web and image workflows for
the selected revision and the Homestacks render and strict Kubernetes
schema checks for the revised draft. Obtain specific approval before
configuring the MacBook, reconciling the draft or publishing rollout refs.

Run a synthetic acquisition and check copy publication, same-directory
hard-link publication, file and directory sync, and exact bytes. Verify
adoption leaves the mounted existing fixture unchanged, then restart the
workloads and verify remount, SQLite reopen, no duplicate placement and
retained catalog state. Rehearse rollback by reverting only the isolated
GitOps change, confirming the pods and mounts are gone, then removing the
test export and stopping its service if it was started for the rehearsal.
Retain the state claims and volume until evidence has been collected.

The current Bonnyread image workflow builds on pull requests and publishes a
digest on pushes to `main`. A checked pull-request build alone does not
provide the published digest needed by this draft.
