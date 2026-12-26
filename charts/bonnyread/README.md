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
| DEP-052 database | `driver`, `existingSecret` (key `dsnKey`, default `dsn`) and an optional CNPG `Cluster` are implemented. `listenDsn` is missing because the core has no `DB_LISTEN_DSN` yet. |
| DEP-053 migrations | Hook Job implemented (PostgreSQL; `migrate up` is PostgreSQL-only). The core has no `MIGRATE=off` yet, so pods also apply pending migrations at startup. |
| DEP-054 data | SQLite: ReadWriteOnce PVC, kept on uninstall, `Recreate` strategy. PostgreSQL: `emptyDir`. |
| DEP-055 media | `media.volumes[]` mounted at the same path on every pod. |
| DEP-056 probes | startup and liveness probes on `/livez`, readiness on `/readyz`, grace period 30 s, `preStop` sleep 5 s (the sleep action, because the image has no shell). The core has no `READINESS_DRAIN` yet. |
| DEP-057 no RBAC | ServiceAccount without roles, `automountServiceAccountToken: false`. |
| DEP-058 no sticky sessions | `sessionAffinity: None`, no affinity annotations. |
| DEP-059 SSE ingress | ingress-nginx buffering off and 3600 s timeouts by default. For Traefik, see the comment in `values.yaml`. |
| DEP-060 other values | Monitors with `bearerTokenSecret` and pod security defaults are implemented. Missing: the post-install hook that creates the Metrics scraper key (the core has no `admin create-service-account` command), `auth.oidc.providers[]` seeding, `auth.bootstrapOwner.oidcGroup` and `trustedProxies`, because the core does not read those settings yet. |
| DEP-011 admin listener | `adminListener.enabled` adds port 9979. It is off by default because the core does not serve the admin listener yet. Metrics are scraped on the main port meanwhile. |
