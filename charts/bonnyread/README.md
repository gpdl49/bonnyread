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

## Tracker proxy on Sinkhole

Deploy this values file as a **separate Helm release**. Kubernetes can run the same proxy as a ClusterIP Service by omitting the service block. 3proxy and Squid both support Basic authentication and HTTP CONNECT. The chart uses the upstream 3proxy BusyBox image for its small footprint and direct numeric destination ACLs. Its SHA-256 index includes Linux amd64 and arm64. The proxy runs without capabilities, disables request logs, and applies its destination ACL to the resolved address used for the upstream connection. Add the cluster's actual internal ranges to `extraDeniedCIDRs` if they use addresses outside the built-in denied ranges, including any site-specific NAT64 prefix or public Service ranges. The built-in rules cover standard private and reserved addresses and both Tailscale ranges.

```yaml
core:
  enabled: false
trackerProxy:
  enabled: true
  existingSecret: sinkhole-tracker-proxy-auth
  service:
    type: LoadBalancer
    loadBalancerClass: tailscale
    advertisedHost: tracker-proxy.example.ts.net
    annotations:
      tailscale.com/hostname: tracker-proxy
      tailscale.com/tags: tag:tracker-proxy
```

Create `sinkhole-tracker-proxy-auth` in the proxy release namespace. Its `users` key contains a 3proxy record such as `<username>:CL:<password>`. Use a nonempty, high-entropy password and an alphanumeric username and password to avoid configuration delimiters. Restart the proxy Deployment after rotating the Secret and update the saved credentials in Bonnyread. Proxy authentication uses Basic over HTTP, so keep access on trusted cluster links and the encrypted tailnet. [3proxy configuration](https://3proxy.org/doc/man3/3proxy.cfg.3.html) · [Tailscale operator service exposure](https://tailscale.com/docs/kubernetes-operator/quickstart)

## Bonnyread and qBittorrent on Centerpoint

This example uses existing PostgreSQL, NZBFast and an indexer. Use the published Bonnyread image tag for your version, an existing shared claim, and the actual CIDRs the pod sees for traffic from other pods, Services and kubelets. The workload uses the primary pod interface (`eth0`) for those replies.

```yaml
image:
  tag: sha-<bonnyread-commit>
publicOrigin: https://bonnyread.example.invalid
database:
  existingSecret: centerpoint-bonnyread-db
indexer:
  url: http://indexer.media.svc.cluster.local:9696
nzbfast:
  url: http://nzbfast.media.svc.cluster.local:6789
auth:
  bootstrapOwner:
    username: owner
secrets:
  existingSecret: centerpoint-bonnyread-secrets
paths:
  downloads: /media/downloads
  library: /media/movies
  tvLibrary: /media/tv
media:
  volumes:
    - name: shared
      existingClaim: bonnyread-media
      mountPath: /media
qbittorrent:
  bundled:
    enabled: true
    existingSecret: centerpoint-qbittorrent-auth
    downloadVolume: shared
    state:
      size: 2Gi
      storageClass: example-rwo
    vpn:
      tailscale:
        enabled: true
        authSecret: centerpoint-tailscale-auth
        authMode: oauthClientSecret
        hostname: bonnyread-torrents
        exitNode: se-example-001
        tags: [tag:bonnyread-torrents]
        clusterCIDRs: [10.244.0.0/16, 10.96.0.0/16, 192.168.20.0/24]
        tunDeviceResource: devices.example.com/tun
        state:
          size: 1Gi
          storageClass: example-rwo
```

| Centerpoint Secret | Keys |
|---|---|
| `centerpoint-bonnyread-db` | `dsn` |
| `centerpoint-bonnyread-secrets` | `indexer-key`, `nzbfast-key`, `owner-password` |
| `centerpoint-qbittorrent-auth` | `username` (ASCII alphanumeric), `password` (nonempty) |
| `centerpoint-tailscale-auth` | `oauthClientSecret` with the `?ephemeral=false` suffix. Grant the OAuth client permission to create auth keys for the selected tags. For `authMode: authKey`, use an `authKey` key holding a non-ephemeral auth key and preapprove it when required by the tailnet. |

Create the download directory before installing and grant the shared workload UID/GID write access. Existing claims can be selected with `qbittorrent.bundled.state.existingClaim` and `qbittorrent.bundled.vpn.tailscale.state.existingClaim`. Retain the Tailscale claim to keep the same device across replacements. Restart the qBittorrent Deployment to reread Web API credentials after a rotation and update Bonnyread’s saved credentials. For a release named `bonnyread`, use `http://bonnyread-qbittorrent:8080` with **qBittorrent WebUI login**. Bundling qBittorrent works with the VPN disabled by omitting the `vpn` block.

The VPN pod needs Pod Security Admission enforcement level **Privileged**, or a targeted exemption from Baseline/Restricted. Neither VPN container uses `privileged: true`. The short firewall init and Tailscale sidecar receive `NET_ADMIN` and qBittorrent keeps zero capabilities. The official Tailscale image runs in kernel mode and requires `/dev/net/tun` in the sidecar. Set `tunDeviceResource` to the extended resource that injects it. An empty value uses a character-device host mount, which only works when the container runtime also allows the device to be opened. On modern containerd/runc, including Talos installations with that device restriction, use a TUN device plugin or another supported device injection mechanism. The firewall uses native nftables and requires kernel nftables and conntrack support. [Tailscale container settings](https://tailscale.com/docs/features/containers/docker/docker-params) · [TUN device and Kubernetes permissions](https://tailscale.com/docs/kubernetes-operator/reference/rbac)

See the [operations guide](../../docs/operations.md#tracker-proxy-and-torrent-vpn) for the tailnet policy and the exit-node check.

## Upgrade from 0.1.x

- Check the release’s current database and take a backup before upgrading. Existing PostgreSQL installs must keep the same database or CloudNativePG cluster and Secret configuration.
- To enable bundling on an existing release, pass an updated values file or use `--reset-then-reuse-values` so Helm loads the new bundled defaults along with your saved settings.
- An existing SQLite release blocks an attempted upgrade to PostgreSQL, including when PostgreSQL comes from the new defaults. To keep a SQLite test install, explicitly pass `database.driver=sqlite` and `database.sqliteForTests=true` and retain its existing `persistence.data` settings and release name. This also applies when using `--reuse-values`.
- To move a SQLite database to PostgreSQL, stop writes, back up the SQLite data, migrate with the applicable Bonnyread data tooling, and verify the destination before installing a new release pointing at it. Retain the original claim until the migrated data is verified.
- The upgrade checks the existing Deployment before running migration hooks. Keep the release name, namespace and name overrides, and use `helm upgrade --dry-run=server --hide-secret` to preview an upgrade with access to the existing Deployment.

## Checks

`scripts/check-chart` runs strict Helm lint, renders all PostgreSQL and NZBFast combinations and SQLite tests, validates resources with kubeconform, and checks render guards. The Chart workflow also creates a disposable kind cluster, exercises install and upgrade with both bundled services, checks shared-file operations and external connections, and verifies the guard against changing a legacy SQLite release’s driver. A dedicated dual-stack kind job tests proxy authentication and destination refusals, connected and disconnected kernel VPN traffic with a disposable Headscale server, continued Web API access during VPN failure, and the leak detector with the firewall removed.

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
