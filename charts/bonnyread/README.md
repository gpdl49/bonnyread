# Bonnyread Helm chart

Bonnyread runs on Kubernetes 1.30 or later. P1 uses one replica and PostgreSQL 15 or later. Select an existing PostgreSQL database through a Secret or enable the optional CloudNativePG cluster. SQLite is for tests and development only.

See the [operations guide](../../docs/operations.md) for installation, upgrades and recovery.

## Existing PostgreSQL and NZBFast

Create the target PostgreSQL database and a Secret in the release namespace. Store its connection URL under `dsn`, or set `database.dsnKey` to the key you use. Give the database role permission to migrate the schema. For a transaction-pooling PgBouncer, set `database.listenDsnKey` to the Secret key containing the direct or session-pooled connection URL for LISTEN.

Create a second Secret containing `indexer-key`, `nzbfast-key` and `owner-password`. The key names can be changed under `secrets.keys`. Mount the shared downloads storage in Bonnyread and the external NZBFast with matching paths, or configure path mapping in Bonnyread. See the [external PostgreSQL and NZBFast values](ci/postgres-ha-values.yaml) for a media PVC example. Set `replicaCount: 1` for P1.

The core can start without upstream connections and accept them during first run. The chart requires `indexer.url` and, for external NZBFast, `nzbfast.url`.

```sh
helm install bonnyread charts/bonnyread --namespace media \
  --set-string 'image.tag=sha-<commit>' \
  --set database.existingSecret=bonnyread-db \
  --set indexer.url=https://indexer.example \
  --set nzbfast.url=http://nzbfast:6789 \
  --set auth.bootstrapOwner.username=owner \
  --set secrets.existingSecret=bonnyread-secrets \
  -f media-values.yaml
```

## Bundled PostgreSQL and NZBFast

Install a [CloudNativePG operator](https://cloudnative-pg.io/documentation/) supported on your cluster first. Set `database.cnpg.enabled: true` and omit `database.existingSecret`. The chart creates a cluster and uses the operator-generated Secret. The first pod runs migrations at startup. For upgrades the migration Job runs before the workloads roll. Size the data PVC under `database.cnpg.storage`. Set `database.cnpg.instances: 1` if you want one PostgreSQL instance as well as one Bonnyread replica.

Either database choice works with either NZBFast choice. For bundled NZBFast, omit `nzbfast.url`, enable `nzbfast.bundled.enabled` and set `nzbfast.bundled.serversSecret` to a Secret in the release namespace. Its `config.json` key, configurable through `nzbfast.bundled.serversKey`, holds a native NZBFast JSON document. Provide a `servers` array. Each entry includes `host`, `port`, `tls`, `username`, `password`, `connections`, `enabled` and `level`. Create this file privately and use `kubectl create secret generic news-servers --from-file=config.json=/path/to/private/config.json`. The API key comes from the Secret in `secrets.existingSecret` under `secrets.keys.nzbfastKey`. Use a nonempty key. See the [bundled values example](ci/bundled-values.yaml), substituting your image and indexer.

The chart pulls the upstream NZBFast image from Docker Hub using its Linux amd64/arm64 manifest digest. See `nzbfast.bundled.image` in [values.yaml](values.yaml) for the bundled version. Renovate updates it in the same pull request as the [qualification manifest](../../internal/domain/downloads/nzbfast/qualification.json). It exposes NZBFast through a ClusterIP Service on port 6789. Bonnyread uses this Service automatically. NZBFast startup reapplies the chart settings for movies and TV and the two Secret inputs. After changing a Secret, restart both deployments for an API key rotation, or restart the NZBFast deployment for a server configuration change. The state PVC holds the queue and history as well as private copies of the settings and credentials. The chart keeps this PVC on uninstall. Use `nzbfast.bundled.state.existingClaim` to reuse a prepared PVC, or set `nzbfast.bundled.state.storageClass` and `nzbfast.bundled.state.size` for a new claim.

### Shared files

Set `nzbfast.bundled.downloadVolume` to the name of the `media.volumes` entry containing `paths.downloads`. NZBFast mounts that claim at the same absolute download path as Bonnyread. When the media mount is a parent, NZBFast mounts its download subdirectory only. Create the download directory before installing, along with any configured library directories. Ensure the filesystem allows both workloads to write as UID/GID 65532 by default. On storage that manages ownership on the server, set the directory ownership or permissions there. Bundled NZBFast inherits Bonnyread’s `podSecurityContext` so even owner-only files have the same owner in both containers. External NZBFast storage permissions are managed by the operator.

For hardlinks into a library, keep the download and library trees on the same filesystem and under the same Bonnyread volume mount. Choose storage that can be mounted by both workloads on the nodes where they run. Use ReadWriteMany storage for cross-node access.

## Upgrade from 0.1.x

- Check the release’s current database and take a backup before upgrading. Existing PostgreSQL installs must keep the same database or CloudNativePG cluster and Secret configuration.
- To enable bundling on an existing release, pass an updated values file or use `--reset-then-reuse-values` so Helm loads the new bundled defaults along with your saved settings.
- An existing SQLite release blocks an attempted upgrade to PostgreSQL, including when PostgreSQL comes from the new defaults. To keep a SQLite test install, explicitly pass `database.driver=sqlite` and `database.sqliteForTests=true` and retain its existing `persistence.data` settings and release name. This also applies when using `--reuse-values`.
- To move a SQLite database to PostgreSQL, stop writes, back up the SQLite data, migrate with the applicable Bonnyread data tooling, and verify the destination before installing a new release pointing at it. Retain the original claim until the migrated data is verified.
- The upgrade checks the existing Deployment before running migration hooks. Keep the release name, namespace and name overrides, and use `helm upgrade --dry-run=server --hide-secret` to preview an upgrade with access to the existing Deployment.

## Checks

`scripts/check-chart` runs strict Helm lint, renders all PostgreSQL and NZBFast combinations and SQLite tests, validates resources with kubeconform, and checks render guards. The Chart workflow also creates a disposable kind cluster, exercises install and upgrade with both bundled services, checks shared-file operations and external connections, and verifies the guard against changing a legacy SQLite release’s driver.

## Conformance (DEP-050..DEP-060)

| Requirement | Status |
|---|---|
| DEP-050 templates | Deployment, Service, Ingress, migrate Job, ServiceMonitor and PodMonitor (optional), PDB (`replicaCount > 1`), NetworkPolicy (optional), Secret (only without `existingSecret`), NOTES.txt; plus ServiceAccount, data PVC and CNPG Cluster. |
| DEP-051 replica guard | Implemented and tested. |
| DEP-052 database | `driver`, `existingSecret` (key `dsnKey`, default `dsn`), optional `listenDsnKey` (mounted as `BONNYREAD_DB_LISTEN_DSN_FILE`, DEP-018) and an optional CNPG `Cluster` are implemented. |
| DEP-053 migrations | Hook Job implemented (PostgreSQL). Pods run with `BONNYREAD_MIGRATE=off`: while migrations they need are pending they answer `/livez` and fail `/readyz`, log the reason, and start once the hook has migrated (DEP-092). With `cnpg.enabled` the hook runs on upgrades only, so pods keep `BONNYREAD_MIGRATE=auto`. |
| DEP-054 data | SQLite: ReadWriteOnce PVC, kept on uninstall, `Recreate` strategy. PostgreSQL: `emptyDir`. |
| DEP-055 media | `media.volumes[]` mounted at the same path on every pod. |
| DEP-056 probes | startup and liveness probes on `/livez`, readiness on `/readyz`, grace period 30 s, `preStop` sleep 5 s (the sleep action, because the image has no shell). `readinessDrain` defaults to 5 s and `shutdownGrace` defaults to 17 s. The chart checks that `terminationGracePeriodSeconds` covers the sleep, readiness drain, worker grace, and 3 s for closing. |
| DEP-057 no RBAC | ServiceAccount without roles, `automountServiceAccountToken: false`. |
| DEP-058 no sticky sessions | `sessionAffinity: None`, no affinity annotations. |
| DEP-059 SSE ingress | ingress-nginx buffering off and 3600 s timeouts by default. For Traefik, see the comment in `values.yaml`. |
| DEP-060 other values | Monitors with `bearerTokenSecret` and pod security defaults are implemented. With PostgreSQL and no `bearerTokenSecret.name`, `metrics.scraperKey.create` generates a key into `<fullname>-metrics-scraper` (kept across upgrades) and a `post-install,post-upgrade` hook registers it with `bonnyread admin create-service-account --preset metrics --key-file` (idempotent; no RBAC). With SQLite the pod holds the database, so create the key in the UI. `auth.oidc.providers[]` is passed as `BONNYREAD_OIDC_SEED` with each `clientSecretRef` mounted as a file, and `auth.bootstrapOwner.oidcGroup` as `BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP`. Missing: a `trustedProxies` value. The core reads `BONNYREAD_TRUSTED_PROXIES`, so set it with `extraEnv`. |
| DEP-011 admin listener | On by default: `BONNYREAD_ADMIN_ADDR=:9979` serves `/metrics`, `/metrics/cluster`, `/livez` and `/readyz`; the monitors scrape it and the Ingress never routes to it. `adminListener.pprof` adds `/debug/pprof`, which requires a `system:manage` credential. |


## Bootstrap environment

Use a chart and image from the same revision when upgrading across the environment naming change. The chart sets `BONNYREAD_BASE_URL` from `publicOrigin`. Include the mount path in that URL if needed. Use [the operator reference](../../docs/operations.md#bootstrap-environment) for any keys you supply with `extraEnv`.
