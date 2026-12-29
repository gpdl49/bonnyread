# Bonnyread Helm chart

Installs the Bonnyread core on Kubernetes 1.30 or later: one replica on SQLite (the default), or several replicas on PostgreSQL 15 or later (topology C, `docs/spec/13-deployment.md`).

```sh
helm install bonnyread charts/bonnyread --namespace media \
  --set image.tag=sha-<commit> \
  --set indexer.url=https://indexer.example \
  --set nzbfast.url=http://nzbfast:9090 \
  --set auth.bootstrapOwner.username=owner \
  --set secrets.existingSecret=bonnyread-secrets
```

The secret needs the keys `indexer-key`, `nzbfast-key` and `owner-password` (names configurable under `secrets.keys`). Without `secrets.existingSecret`, the chart creates the secret from `secrets.values`.

The chart still requires `indexer.url` and `nzbfast.url`, although the core now starts without them and lets first run add them.

## High availability

```yaml
replicaCount: 3
database:
  driver: postgres
  existingSecret: bonnyread-db   # key "dsn": postgres://...
media:
  volumes:
    - {name: media, existingClaim: media, mountPath: /media}
```

Rendering fails when `replicaCount > 1` and `database.driver` is not `postgres`. A `pre-install,pre-upgrade` hook Job runs `bonnyread migrate up` before pods roll. A failed Job aborts the release, and running pods keep the unchanged schema. With `database.cnpg.enabled` the chart creates a CloudNativePG `Cluster` and reads its generated `<fullname>-db-app` secret. That cluster does not exist before the first install, so the hook runs on upgrades only and the first pod migrates at startup.

## Checks

`scripts/check-chart` lints every `ci/*-values.yaml` case with `--strict`, renders it, validates it with kubeconform (CRD schemas from the datreeio catalog) and asserts the spec invariants and render guards. The `Chart` workflow runs it.

## Conformance (DEP-050..DEP-060)

| Requirement | Status |
|---|---|
| DEP-050 templates | Deployment, Service, Ingress, migrate Job, ServiceMonitor and PodMonitor (optional), PDB (`replicaCount > 1`), NetworkPolicy (optional), Secret (only without `existingSecret`), NOTES.txt; plus ServiceAccount, data PVC and CNPG Cluster. |
| DEP-051 replica guard | Implemented and tested. |
| DEP-052 database | `driver`, `existingSecret` (key `dsnKey`, default `dsn`), optional `listenDsnKey` (mounted as `BONNYREAD_DB_LISTEN_DSN_FILE`, DEP-018) and an optional CNPG `Cluster` are implemented. |
| DEP-053 migrations | Hook Job implemented (PostgreSQL). Pods run with `BONNYREAD_MIGRATE=off`: while migrations they need are pending they answer `/livez` and fail `/readyz`, log the reason, and start once the hook has migrated (DEP-092). With `cnpg.enabled` the hook runs on upgrades only, so pods keep `MIGRATE=auto`. |
| DEP-054 data | SQLite: ReadWriteOnce PVC, kept on uninstall, `Recreate` strategy. PostgreSQL: `emptyDir`. |
| DEP-055 media | `media.volumes[]` mounted at the same path on every pod. |
| DEP-056 probes | startup and liveness probes on `/livez`, readiness on `/readyz`, grace period 30 s, `preStop` sleep 5 s (the sleep action, because the image has no shell). `BONNYREAD_READINESS_DRAIN=5s` (`readinessDrain`) keeps `/readyz` failing after SIGTERM before connections close. |
| DEP-057 no RBAC | ServiceAccount without roles, `automountServiceAccountToken: false`. |
| DEP-058 no sticky sessions | `sessionAffinity: None`, no affinity annotations. |
| DEP-059 SSE ingress | ingress-nginx buffering off and 3600 s timeouts by default. For Traefik, see the comment in `values.yaml`. |
| DEP-060 other values | Monitors with `bearerTokenSecret` and pod security defaults are implemented. With PostgreSQL and no `bearerTokenSecret.name`, `metrics.scraperKey.create` generates a key into `<fullname>-metrics-scraper` (kept across upgrades) and a `post-install,post-upgrade` hook registers it with `bonnyread admin create-service-account --preset metrics --key-file` (idempotent; no RBAC). With SQLite the pod holds the database, so create the key in the UI. `auth.oidc.providers[]` is passed as `OIDC_SEED` with each `clientSecretRef` mounted as a file, and `auth.bootstrapOwner.oidcGroup` as `BOOTSTRAP_OWNER_OIDC_GROUP`. Missing: a `trustedProxies` value. The core reads `TRUSTED_PROXIES`, so set it with `extraEnv`. |
| DEP-011 admin listener | On by default: `BONNYREAD_ADMIN_ADDR=:9979` serves `/metrics`, `/metrics/cluster`, `/livez` and `/readyz`; the monitors scrape it and the Ingress never routes to it. `adminListener.pprof` adds `/debug/pprof`, which requires a `system:manage` credential. |
