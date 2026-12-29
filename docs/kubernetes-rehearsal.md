# Isolated Kubernetes rehearsal

This is the existing disposable SQLite development smoke test. The P1 deployment uses one Helm-managed application replica with PostgreSQL (D35, D36). See the [operations guide](operations.md) for the PostgreSQL chart and recovery rehearsal. The supervised P1 trial uses a separate test library and separate download clients (D42).

Use this profile to check the shipped web UI, first Owner, fixture metadata,
probes, and SQLite persistence on a disposable Kubernetes installation. The
fixture sidecar serves the synthetic **Lantern Harbor** movie over pod
loopback. The downloader setting points to an unused loopback port. Leave
download, import, adoption, and external connection actions outside this smoke
test. The [first-live design](design/first-live.md) and
[qualification record](audit/first-live-qualification.md) describe the broader
acquisition and storage qualification. The external GitOps repository owns
its Helm release, routing, and shared media volumes.

## Render and verify offline

Use Python 3 from the Bonnyread checkout. Supply a fresh rehearsal namespace,
an explicit storage class that provisions a dedicated local filesystem for SQLite, and
the immutable image from the selected revision's successful Image workflow
on `main`. The [workflow](../.github/workflows/image.yaml) writes the published
digest to its summary. A pull-request build supplies build evidence only.
The example values below are synthetic. Replace the digest and storage class
before an authorized run.

```fish
set ns bonnyread-rehearsal-demo
set storage_class example-local-rwo
set image ghcr.io/gpdl49/bonnyread@sha256:(string repeat -n 64 a)
set work (mktemp -d)

set preflight_args --namespace $ns --storage-class $storage_class --image $image
./scripts/preflight-kubernetes-rehearsal $preflight_args > "$work/rehearsal.json"
./scripts/preflight-kubernetes-rehearsal $preflight_args --check "$work/rehearsal.json"
```

The preflight compares the JSON resource list with the repository's
[synthetic profile](../testdata/kubernetes-rehearsal/manifest.json) after
binding those three inputs. It catches edits such as adding a public Service,
mounting a different claim, changing probe paths, adding inline credentials,
or changing one of the two image references. It uses local files and the
Python standard library. Kubernetes schema and admission, registry access,
volume provisioning, and network policy enforcement require separate
verification. Run the offline regression suite with
`python3 scripts/test_preflight_kubernetes_rehearsal.py`.

## Operator run

Use a disposable context with NetworkPolicy enforcement, permission to
port-forward, access to the selected image, and a dedicated dynamically
provisioned RWO filesystem. Check the provisioner and reclaim policy first.
SQLite requires local filesystem locking and sync semantics. Use a fresh
claim with its own backing volume and keep the download, movie, and TV
directories on their independent disposable `emptyDir` mounts. The
[deployment spec](spec/13-deployment.md) covers DEP-016/017 and DEP-054.

Set `context` to the disposable kubeconfig context. Check the render again
with the actual image and storage class. In the commands below, namespace
creation must succeed before continuing. An AlreadyExists error means
choose a fresh namespace and render again.

```fish
jq -e '.items[0] | select(.kind == "Namespace")' "$work/rehearsal.json" > "$work/namespace.json"
kubectl --context "$context" create -f "$work/namespace.json"
jq -e '.items[1] | select(.kind == "NetworkPolicy")' "$work/rehearsal.json" > "$work/network-policy.json"
kubectl --context "$context" create -f "$work/network-policy.json"
```

Create fresh credentials under the private temporary directory. Keep the Owner
password available in a private password manager for the UI smoke. The
Deployment reads the Owner, indexer, and placeholder downloader credentials
from mounted files. The sidecar reads the indexer key and NNTP password
through Secret key references. The Secret belongs to this namespace.

```fish
umask 077
mkdir "$work/bootstrap"
for key in owner-password indexer-key downloader-key nntp-password
    openssl rand -hex 24 > "$work/bootstrap/$key"; or break
end
```

Continue after all four credentials are generated successfully.

```fish
kubectl --context "$context" -n "$ns" create secret generic bonnyread-bootstrap --from-file="$work/bootstrap"
kubectl --context "$context" apply -f "$work/rehearsal.json"
kubectl --context "$context" -n "$ns" rollout status deployment/bonnyread --timeout=180s
kubectl --context "$context" -n "$ns" get pods,pvc
```

Check that the claim is bound to a newly provisioned volume with the
intended backing filesystem. Record the namespace, PVC UID and PV identity,
the Pod UID, configured image and actual `imageID` for both containers, and
the node architecture. An OCI index digest can resolve to a different
platform manifest digest in runtime status. Compare the reported runtime
identity with the corresponding platform manifest or image config digest.
Record the expected mapping and redact infrastructure details in shared evidence.
Investigate any mount, permission, Secret, image-pull, or probe events before
continuing. Readiness follows startup migrations and DB availability, and
fails while the pod drains. Use the app listener for all three probes (DEP-012/056).

In a separate terminal, with the same context and namespace, start the
loopback-only forward and keep it open during the smoke.

```fish
kubectl --context "$context" -n "$ns" port-forward --address 127.0.0.1 deployment/bonnyread 7979:7979
```

1. In another terminal, check both endpoints. Each must return `204`.
   ```fish
   for probe in livez readyz
       curl --fail --silent --show-error --output /dev/null --write-out '%{http_code}\n' "http://127.0.0.1:7979/$probe"
   end
   ```
2. Open `http://127.0.0.1:7979/` in a fresh browser session. Verify that the
   sign-in form and bundled assets load. Sign in as `rehearsal-owner`, open
   **Movie**, and select **Monitor Lantern Harbor**. Verify **Monitored**
   and refresh to confirm the catalog item reloads. Sign out and verify the
   sign-in form returns.
3. Restart the Deployment with the same digest. Verify the old Pod exits,
   the replacement has a different UID, and the PVC UID and bound PV are
   unchanged. Wait for rollout and restart the port-forward. Recheck both
   probes, sign in again, and verify the same monitored movie. This tests
   SQLite reopen on remount.

A replacement Pod gets fresh `emptyDir` media mounts. First startup writes
`.bonnyread-root` markers for `/library` and `/tv` and registers their
identities in SQLite. After replacement the persisted catalog still has those
identities, and startup leaves the fresh directories unmarked. Expect the
movie root to report `platform.root_unavailable` with reason `missing_marker`
in Owner-authenticated `GET /api/v1/root-folders` and the `tv_root` check to
report `missing_marker` in `GET /api/v1/health`. Verify those results after
the health check runs. Both probes should still return `204` and Lantern
Harbor should remain monitored. Media writes require verified roots. Keep
this rehearsal to catalog and UI checks after replacement. A media rehearsal
needs dedicated volumes that retain the root markers and files.

## Rollback and teardown

Save the pre-update checked render, revision, image digest, and a physical
SQLite archive downloaded from **Backups** before applying a second digest.
Store the archive outside the Pod and its PVC. Use two revisions with a
known compatible catalog and River schema for an in-place rollback. Render
and preflight the candidate with the same namespace and class, apply it,
record the live digest and rerun the smoke. Recheck and reapply the saved
render to restore the prior digest. Verify the replacement Pod, actual
images, probe results, Owner sign-in, monitored movie, and retained claim.
The same `emptyDir` marker loss applies after image changes and rollback.
In a GitOps-managed qualification, revert the isolated release's Git change
and confirm reconciliation.

If a migration changed compatibility, stop the writer before rollback and
restore the pre-update archive with the matching version using the
[SQLite restore procedure](../internal/platform/backup/README.md). Preserve the
post-upgrade state separately. Confirm the restored catalog and probes before
recording rollback as passed. Deleting the namespace also deletes its PVC
and can delete the backing volume. After collecting evidence and any
required archives, stop the port-forward and remove only the disposable
namespace under its recorded reclaim policy. Remove the local credential
files from the private temporary directory. Record which steps ran and which
remain pending.
