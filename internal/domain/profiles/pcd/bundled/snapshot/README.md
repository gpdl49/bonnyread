# Bundled profile database snapshot

A release build may carry a snapshot of the default profile database
(Dictionarry-Hub/database, branch `v2`) and its schema dependency here, so
first boot works offline (07-profiles PRF-015, OPN-062). The snapshot is
written by `scripts/bundle-pcd-snapshot`:

    snapshot.json          repository, branch, commit, schema url, tag and commit
    database/pcd.json      the database tree at that commit (pcd.json, ops/, tweaks/, README*, LICENSE*, NOTICE*)
    database/ops/...
    schema/pcd.json        the schema tree at that tag
    schema/ops/...

No snapshot is committed, and release builds do not run the script
(decided 2026-12-26: network-only for now, OPN-062). The database
repository has no licence file or copyright notice, only `"license": "MIT"`
in its `pcd.json`; whether a release may redistribute it is item 13 of the
RDM-020 legal review. An upstream LICENSE file would unblock bundling.
Without a snapshot, first boot links the database over the network and
retries on schedule until a fetch succeeds.
