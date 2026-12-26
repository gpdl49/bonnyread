# Bundled profile database snapshot

A release build may carry a snapshot of the default profile database
(Dictionarry-Hub/database, branch `v2`) and its schema dependency here, so
first boot works offline (07-profiles PRF-015, OPN-062). The snapshot is
written by `scripts/bundle-pcd-snapshot` as a release step:

    snapshot.json          repository, branch, commit, schema url, tag and commit
    database/pcd.json      the database tree at that commit (pcd.json, ops/, tweaks/, README*, LICENSE*, NOTICE*)
    database/ops/...
    schema/pcd.json        the schema tree at that tag
    schema/ops/...

No snapshot is committed. The database repository has no licence file or
copyright notice, only `"license": "MIT"` in its `pcd.json`, so whether a
release may redistribute it, and with what notice, is pending review.
Without a snapshot, first boot links the database over the network and
retries on schedule until a fetch succeeds.
