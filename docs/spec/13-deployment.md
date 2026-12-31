# 13. Deployment

This file specifies how bonnyread is installed, configured, stored, backed up and upgraded across the three supported topologies: Kubernetes, with deferred designs for desktop, standalone servers and multi-replica operation. It covers `bonnyread service install`, the per-OS installers, the container image, the Helm chart, storage requirements, supported databases, bootstrap configuration, ports and listeners, backups and the upgrade process. Runtime internals (job queue, leases, events, settings, health-check framework) are in `12-platform.md`; pairing and first-owner setup are in `11-api-and-clients.md`. P1 is Helm on Kubernetes with one replica and PostgreSQL. Standalone installs are deferred, and multi-replica deployments are P2 (D35, D36).

**Status (2026-12-27).** The core service, image, chart, `.deb`, `.rpm` and Windows core installer exist.

- DEP-030, DEP-033, DEP-034: no desktop installers; the Tauri bundler is off. DEP-031: the installing user gets pairing rights but not start and stop rights.
- DEP-038: no `.apk`, tarballs, Windows zip or Homebrew formula.
- D35, ARC-055: only the image bundles `ffprobe`. Package users must install it, or imports wait.
- D42: public development images build without project keys. Only official release builds receive the keys. Signing is due for the first public release.
- DEP-044: no `linux/arm/v7` image, because `riversqlite` does not compile for 32-bit targets.
- DEP-060: the chart has no `trustedProxies` value (use `extraEnv`), and it still requires `indexer.url` and `nzbfast.url`.
- The chart defaults to PostgreSQL and can bundle NZBFast (D35, D39; [#390](https://github.com/gpdl49/bonnyread/pull/390)). The `Chart` workflow installs and upgrades both on a temporary cluster and tests the external options.

## Concepts

| Term | Definition |
|---|---|
| Core | The single `bonnyread` Go binary (API, workers, embedded web UI). |
| Node | One running core process. In Kubernetes, one pod. |
| Topology A / B / C | Desktop single-user; home server; Kubernetes HA (DEP-001). |
| Data directory (`<data>`, `BONNYREAD_DATA_DIR`) | Holds development SQLite data, TLS material, the local endpoint and caches. In HA it is node-local and disposable (A2). |
| State directory (`BONNYREAD_STATE_DIR`) | Node-local: lock file, compilation cache, temp and extraction scratch. Defaults to `<data>/state`. |
| Bootstrap config | Values needed before the database is open or that differ per node (A8). Everything else is a database setting (D16). |
| Admin listener | An optional second HTTP listener for metrics, probes and profiling. |
| Local endpoint | The Unix socket or named pipe of `11-api-and-clients.md` API-091. |
| Expand/contract | A migration discipline: release N only adds; release N+1 removes what N stopped using (A7). |

## Requirements

### Topologies

**DEP-001** (MUST) P1 supports Kubernetes through Helm with PostgreSQL. The table includes deferred topology designs (D35, D36):

| | A. Desktop (after P1) | B. Standalone home server (after P1) | C. Kubernetes (D35, D36) |
|---|---|---|---|
| Install | Tauri app installer installs the core as an OS service | Container image or headless package | Helm chart |
| Nodes | 1 | 1 | 1 in P1; several in P2 (D36) |
| Database | To be decided when desktop work resumes | PostgreSQL | PostgreSQL |
| Default bind | `127.0.0.1:7979`, TLS off | `0.0.0.0:7979` (container), `127.0.0.1:7979` (package) | `0.0.0.0:7979` behind an Ingress |
| Clients | Tauri app via local endpoint and loopback; others after LAN access is enabled | Browser, Tauri, phones via a reverse proxy | Browser, Tauri, phones via the Ingress |

_Source: D18; design/identity-api-deployment.md §3.10._

**DEP-002** (MUST) P1 **MUST** run a single application replica on Kubernetes (D35, D36). Multi-replica Kubernetes deployment, rolling upgrades and failover tests are P2 (D36).

**DEP-003** (MUST) [After P1, D35] Desktop "Allow access from other devices" (Owner only, `system:manage`): requires the Owner to have TOTP (IAM-024); sets TLS mode `self-signed` (DEP-013); binds `0.0.0.0:7979`; on Windows adds an inbound firewall rule through an elevated helper triggered from the tray app; starts mDNS `_bonnyread._tcp` advertisement. Disabling it reverses each step.

The switch is `GET`/`PUT /api/v1/system/lan-access` and is offered only when the deployment leaves the listener to it: a loopback `BONNYREAD_HTTP_ADDR` and public origin, no `BONNYREAD_TRUSTED_PROXIES` and no explicit `BONNYREAD_TLS_MODE`. The choice is kept in `<data>/lan-access.json`. While TLS is on, plain HTTP on the same port is served to loopback peers only, so the desktop app and a local browser keep `http://127.0.0.1:7979`, and cookies set over TLS are `Secure`. The Windows rule pair is named `Bonnyread LAN access` (TCP on the listener port and UDP 5353, limited to the core executable and to private and domain networks); the helper is `bonnyread firewall add|remove|status`, and `service uninstall` removes the rules. In this topology the listener also refuses DNS rebinding: a `Host` that is neither an IP literal nor a name of this machine (`localhost`, the public origin's host, the OS host name and its `.local` names) gets 421 `host_not_allowed`, and an `Origin` naming any other host gets 403 `origin_not_allowed`.

**DEP-004** (SHOULD) The documentation provides reverse-proxy recipes for Caddy, Traefik and Nginx Proxy Manager: HTTP/2 to clients, response buffering off and read timeout ≥ 1 hour for `/api/v1/events`, `X-Forwarded-*` headers set, and `BONNYREAD_TRUSTED_PROXIES` configured to the proxy's address.

### Ports and listeners

**DEP-010** (MUST) The main listener defaults to port **7979** and serves the web UI, `/api/v1` and SSE. Base-path hosting is set by `BONNYREAD_BASE_URL` (DEP-061).

**DEP-011** (MUST) The admin listener (`BONNYREAD_ADMIN_ADDR`, default off; `:9979` in the Helm chart) serves `/metrics` (per-node process metrics), `/metrics/cluster` (database-derived gauges, identical from any node, A9), `/livez`, `/readyz`, and `/debug/pprof` only when `BONNYREAD_PPROF=true`. `/metrics` and `/metrics/cluster` require a credential with `metrics:read`; `/debug/pprof` requires `system:manage`. The Ingress never routes to the admin listener. [OPN-137]

**DEP-012** (MUST) Probes are unauthenticated and return no detail beyond status: `/livez` is 200 while the process is responsive; `/readyz` is 200 only when the database is reachable, the schema is compatible (DEP-091), the Postgres LISTEN connection is subscribed (Postgres only) and the node is not draining. Both are served on the main listener and on the admin listener. Domain health (indexers, clients, storage) **MUST NOT** affect readiness. `bonnyread healthcheck` calls `/livez` for container health checks. [OPN-138]

**DEP-013** (MUST) TLS mode (`BONNYREAD_TLS_MODE`) is `off`, `self-signed` or `files`. `self-signed` generates an ECDSA P-256 key and certificate in `<data>/tls/` (mode `0600`) on first use and exposes the SPKI SHA-256 fingerprint for pinning (`11-api-and-clients.md` API-082, API-099). `files` reads `BONNYREAD_TLS_CERT_FILE` and `BONNYREAD_TLS_KEY_FILE` and reloads them when they change.

### Databases

**DEP-015** (MUST) PostgreSQL ≥ 15 **MUST** be used for real deployments. The core checks `server_version` and refuses versions below 15. SQLite is for development and tests (D35).

**DEP-016** (MUST) More than one node requires PostgreSQL (D14). On SQLite the core takes an exclusive `flock` on `<data>/bonnyread.lock` and refuses to start with "another instance is running" if it is held.

**DEP-017** (MUST) The SQLite database **MUST** be on a local filesystem. The documentation states that NFS/SMB are unsupported, and the core **SHOULD** raise a health issue when the OS reports a network filesystem type for `<data>`.

**DEP-018** (MUST) PgBouncer is supported only in **session** pooling mode. Transaction and statement pooling are unsupported. The LISTEN connection uses `BONNYREAD_DB_LISTEN_DSN` (default: `BONNYREAD_DB_DSN`), which **MUST** be a direct or session-pooled connection (A4).

**DEP-019** (MUST) The core does not use read replicas in v1; every node reads and writes the primary.

**DEP-020** (MUST) [Outside P1, D35] The existing `bonnyread db copy --from sqlite:<path> --to postgres:<dsn>` tool copies a stopped SQLite development database into an empty PostgreSQL database and verifies row counts.

**DEP-021** (MUST) `BONNYREAD_DB_DSN` accepts `postgres://…` and `postgresql://…` URLs. An empty value selects SQLite in the state directory for development and tests.

### OS service installation

**DEP-030** (MUST) [After P1, D35] The desktop bundle ships the core binary as a resource that is **installed as an OS service**, not a Tauri sidecar started by the app: the core keeps running when the app is closed, and for system services when the user logs out. The desktop app and its local core are installed and upgraded together and are always the same version. Uninstalling removes the service and keeps the data directory unless the user chooses to delete it.

**DEP-031** (MUST) [After P1, D35] The installer grants the installing user: start/stop rights on the service; local pairing (`--grant-pairing`, `11-api-and-clients.md` API-093); and, on Linux and macOS daemon installs, membership of the `bonnyread` group.

**DEP-032** (MUST) [After P1, D35] One implementation installs services on every OS: `bonnyread service install|uninstall|start|stop|status [--data DIR] [--user ACCOUNT] [--grant-pairing USER]`, built on `kardianos/service` (Windows SCM, systemd, launchd). Installers call it; no installer writes service definitions itself.

**DEP-033** (MUST) [After P1, D35] Windows: an NSIS per-machine installer (Tauri 2 bundler) whose `NSIS_HOOK_POSTINSTALL` runs `bonnyread.exe service install` and `NSIS_HOOK_PREUNINSTALL` runs `service uninstall`. An MSI via WiX fragments **MAY** be offered. The service runs under the virtual account `NT SERVICE\bonnyread`, never LocalSystem. Data: `%ProgramData%\bonnyread`. No firewall rule is added unless LAN access is enabled (DEP-003).

**DEP-034** (MUST) [After P1, D35] macOS: by default the app registers a **per-user LaunchAgent** via `SMAppService.agent` on first launch (macOS 13+, no admin rights; runs while the user is logged in), with data in `~/Library/Application Support/bonnyread`. For always-on "server mode", a separate signed `.pkg` (built with `pkgbuild`) installs a **system LaunchDaemon** running as the dedicated user `_bonnyread`, with data in `/Library/Application Support/bonnyread`. The app and `.pkg` **MUST** be Developer ID-signed and notarised. [OPN-023]

**DEP-035** (MUST) [After P1, D35] Linux `.deb` and `.rpm` (Tauri bundler for the desktop app; nfpm for headless packages): the post-install script creates the `bonnyread` system user and group, adds the installing user (`$SUDO_USER` or `$PKEXEC_UID`) to the group, and runs `service install`; the pre-remove script runs `service uninstall`. Data: `/var/lib/bonnyread`.

**DEP-036** (MUST) [After P1, D35] Linux AppImage cannot install a system service; it offers a **systemd user unit** (`systemctl --user`), suggests `loginctl enable-linger`, uses `$XDG_DATA_HOME/bonnyread` as data and `$XDG_RUNTIME_DIR/bonnyread/bonnyread.sock` as the local endpoint.

**DEP-037** (MUST) [After P1, D35] The systemd system unit sets `NoNewPrivileges=yes`, `ProtectSystem=full`, `ProtectHome=read-only`, `PrivateTmp=yes`, `Restart=on-failure`. Media paths under `/home` need a drop-in `ReadWritePaths=`; the root-folder settings UI explains this when a root under `/home` is not writable.

**DEP-038** (MUST) [After P1, D35] Headless builds (goreleaser + nfpm): `.deb`, `.rpm`, `.apk`, tarballs, a Windows zip and a Homebrew formula, all using `service install`. The first Owner is created with the setup URL or bootstrap owner (`11-api-and-clients.md` API-100, API-101).

### Container image

**DEP-040** (MUST) The image is built in stages: static SvelteKit build (Node LTS, Vite 8 with Rolldown) → Go build with `CGO_ENABLED=0` embedding the SPA → final image.

**DEP-041** (MUST) The final base is `gcr.io/distroless/static-debian12:nonroot` or an equivalent static base. It contains the core binary, CA certificates, and statically linked **ffprobe** and **fpcalc** (A6). **alass** is included where its licence allows (A6); ffsubsync is not included. There is no shell and no package manager. Archive extraction (RAR, 7-Zip, zip) is pure Go, so no extraction binaries are added.

**DEP-042** (MUST) The image runs as UID/GID 65532 and works under any arbitrary UID (OpenShift). It has **no** PUID/PGID/UMASK root entrypoint and never starts as root. Users set `user:` (Compose) or `runAsUser`/`fsGroup` (Kubernetes). The umask for created media files is an application setting.

**DEP-043** (MUST) The root filesystem is read-only; `/data` and `/tmp` are writable. The image declares `EXPOSE 7979 9979`, `HEALTHCHECK CMD ["/bonnyread","healthcheck"]`, `BONNYREAD_DATA_DIR=/data`, `BONNYREAD_HTTP_ADDR=0.0.0.0:7979` and `BONNYREAD_SETUP_URL_LOG=true`.

**DEP-044** (MUST) Images are multi-arch `linux/amd64` and `linux/arm64`, and **SHOULD** include `linux/arm/v7` when the pure-Go stack and bundled tools build for it.

**DEP-045** (MUST) [First public release, D42] Images are signed with cosign and carry an SBOM, SLSA provenance and a `go-licenses` report (D5).

**DEP-046** (MUST) Nodes advertise which native tools they have (ffprobe, fpcalc, alass, ffsubsync) so capability-routed jobs run only where the tool exists (A6; `12-platform.md`).

### Helm chart

**DEP-050** (MUST) The chart `charts/bonnyread` contains: `deployment.yaml` (replicas, probes, securityContext, volumes, topologySpreadConstraints), `service.yaml` (http 7979, admin 9979), `ingress.yaml`, `migrate-job.yaml`, `servicemonitor.yaml` and `podmonitor.yaml` (optional), `pdb.yaml` (in P2 when `replicaCount > 1`), `networkpolicy.yaml` (optional), `secret.yaml` (only when no `existingSecret` is given) and `NOTES.txt` (how to obtain the setup URL or use the bootstrap owner).

**DEP-051** (MUST) `replicaCount` defaults to 1. The P1 deployment runs one replica; PostgreSQL is required for multiple replicas in P2 (D35, D36).

**DEP-052** (MUST) The chart **MUST** default to PostgreSQL and support both bundled and external PostgreSQL. For an external database, `database.existingSecret` provides `dsn` and optional `listenDsn` (D35).

**DEP-053** (MUST) Migrations run in a `pre-install,pre-upgrade` hook Job executing `bonnyread migrate up`. Pods run with `BONNYREAD_MIGRATE=off` (DEP-061).

**DEP-054** (MUST) The PostgreSQL deployment **MUST** use `emptyDir` for node-local data. Fetched definitions, PCD data and plug-ins live in the database. The existing SQLite PVC path is for development and tests (D35).

**DEP-055** (MUST) `media.volumes[]`: `{name, existingClaim, mountPath, subPath?}`, ReadWriteMany, mounted at the identical `mountPath` on every pod (D14). Storage layout follows DEP-070–DEP-073.

**DEP-056** (MUST) Probes: `startupProbe` on `/livez` (tolerating a slow first boot), `livenessProbe` on `/livez`, `readinessProbe` on `/readyz`. `terminationGracePeriodSeconds: 30`, a `preStop` sleep of 5 s and `BONNYREAD_READINESS_DRAIN=5s`, so the load balancer stops routing before SSE streams close; the core's shutdown grace fits inside 30 s (`12-platform.md`).

**DEP-057** (MUST) Long-lived connections use database leases and periodic work uses schedule rows (A1; `12-platform.md` §5–§6), so the chart creates **no** Kubernetes RBAC: the ServiceAccount has no permissions and `automountServiceAccountToken: false`.

**DEP-058** (MUST) Sessions, idempotency keys, rate-limit counters and SSE replay are in the database; the chart **MUST NOT** configure sticky sessions.

**DEP-059** (MUST) Ingress defaults are SSE-friendly: for ingress-nginx `nginx.ingress.kubernetes.io/proxy-buffering: "off"` and `proxy-read-timeout: "3600"`; Traefik equivalents are documented.

**DEP-060** (MUST) Other values:
- The chart **MUST** offer a preconfigured NZBFast instance from its upstream image or chart, with shared paths writable by both containers despite default UIDs 65534 and 65532. An external NZBFast remains supported (D39).
- Renovate **MUST** propose NZBFast version updates and run qualification on those PRs. Bonnyread accepts the qualified range, blocks versions below it and warns above it without stopping downloads. Settings drift that threatens imports still blocks (D39). Built: `internal/domain/downloads/nzbfast/qualification.json` lists the qualified releases (1.7.1 to 1.11.0), and one Renovate pull request updates it together with the chart ([#389](https://github.com/gpdl49/bonnyread/pull/389), [#403](https://github.com/gpdl49/bonnyread/pull/403)). No Renovate pull request has been seen yet.
- `metrics.podMonitor` scrapes `/metrics` on every pod; `metrics.serviceMonitor` scrapes `/metrics/cluster` once through the Service (A9). Both use `bearerTokenSecret`: an API key of a *Metrics scraper* service account, supplied or created by a post-install hook running `bonnyread admin create-service-account --preset metrics`.
- `auth.oidc.providers[]` (issuer, clientId, `clientSecretRef`, groups claim, group→role rules) are seeded into the database at install and are then edited in the UI; `auth.bootstrapOwner` (OIDC group, or username plus a password secret).
- Pod security: `runAsNonRoot`, `readOnlyRootFilesystem`, `allowPrivilegeEscalation: false`, drop ALL capabilities, `seccompProfile: RuntimeDefault`.
- `trustedProxies`: the ingress controller's pod CIDR, so client IPs in audit and throttling are real.

### Bootstrap configuration

**DEP-061** (MUST) [P1, D41] Bootstrap configuration **MUST** use only environment variables and built-in defaults. Use `BONNYREAD_<KEY>` for Bonnyread-specific keys and `BONNYREAD_<KEY>_FILE` where a file-backed secret is supported. Upstream OpenTelemetry variables keep their standard names. Keys:

| Key | Default | Notes |
|---|---|---|
| `BONNYREAD_DATA_DIR` | current directory for direct execution (DEP-075 describes installers) | |
| `BONNYREAD_STATE_DIR` | `<data>/state` | node-local |
| `BONNYREAD_DB_DSN` | PostgreSQL supplied by Helm | secret; SQLite fallback in development and tests |
| `BONNYREAD_DB_LISTEN_DSN` | `BONNYREAD_DB_DSN` | Postgres LISTEN; secret |
| `BONNYREAD_DB_MAX_CONNS` | 20 (PostgreSQL) | pool size (`12-platform.md` PLT-016) |
| `BONNYREAD_HTTP_ADDR` | `127.0.0.1:7979` | container image sets `0.0.0.0:7979` |
| `BONNYREAD_ADMIN_ADDR` | empty (off) | Helm: `:9979` |
| `BONNYREAD_BASE_URL` | `http://127.0.0.1:7979` | external URL and sub-path |
| `BONNYREAD_TLS_MODE`, `BONNYREAD_TLS_CERT_FILE`, `BONNYREAD_TLS_KEY_FILE` | `off` | key is secret |
| `BONNYREAD_TRUSTED_PROXIES` | empty | CIDRs allowed to set `X-Forwarded-*` and forward-auth headers |
| `BONNYREAD_LOG_LEVEL`, `BONNYREAD_LOG_FORMAT`, `BONNYREAD_LOG_FILE` | `info`, `json` in containers / `text` on a TTY, none | |
| `BONNYREAD_NODE_ID`, `BONNYREAD_ROLES` | derived, `api,worker` | `12-platform.md` |
| `BONNYREAD_MIGRATE` | `auto` | `auto` migrates at startup; `off` never migrates (Helm) |
| `BONNYREAD_READINESS_DRAIN` | `0s` | Helm sets `5s`. |
| `BONNYREAD_SHUTDOWN_GRACE` | `25s` standalone, `20s` Windows service | Time for running jobs after the drain. Zero skips the wait. Helm sets `17s`. Closing has a separate fixed budget. |
| `BONNYREAD_PPROF` | `false` | |
| `BONNYREAD_ARGON2_MEMORY_KIB`, `BONNYREAD_ARGON2_TIME`, `BONNYREAD_ARGON2_PARALLELISM` | 65536, 3, 2 | floor 19456, 2 (IAM-020) |
| `BONNYREAD_LOCAL_ENDPOINT` | empty | Set to `default` for `<state>/run/bonnyread.sock` or `\\.\pipe\bonnyread` (API-091). |
| `BONNYREAD_LOCAL_PAIRING_PRINCIPALS` | empty | set by `--grant-pairing` |
| `BONNYREAD_SETUP_URL_LOG` | `false` (`true` in the image and headless packages) | API-100 |
| `BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP`, `BONNYREAD_BOOTSTRAP_OWNER_USERNAME`, `BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE` | empty | Supply the password through a file. |
| `BONNYREAD_OIDC_SEED` | empty | providers seeded into the database at first start: a JSON array of `OidcProviderInput` objects (`api/openapi.yaml`); each secret comes from its `clientSecretFile`, and an inline `clientSecret` is refused |
| `BONNYREAD_PLUGINS_ALLOW`, `BONNYREAD_PLUGINS_MAX_MEMORY_MIB`, `BONNYREAD_ALLOW_SCRIPTS` | | `12-platform.md` |
| `OTEL_EXPORTER_OTLP_ENDPOINT`, `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | tracing off | Any shared or trace-specific OTLP exporter setting enables tracing. A shared HTTP endpoint appends `/v1/traces`. A trace-specific HTTP endpoint includes the full path. Use the environment names verbatim. PLT-104. |
| `OTEL_EXPORTER_OTLP_PROTOCOL`, `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL` | `http/protobuf` | Also accepts `grpc`. The trace-specific setting takes precedence. |
| `OTEL_EXPORTER_OTLP_*`, `OTEL_EXPORTER_OTLP_TRACES_*` | exporter defaults | Standard exporter transport settings for headers, timeout, compression and TLS. Trace-specific settings take precedence. |
| `OTEL_SERVICE_NAME`, `OTEL_RESOURCE_ATTRIBUTES` | `bonnyread`, empty | OpenTelemetry resource attributes for traces. |
| `OTEL_TRACES_SAMPLER`, `OTEL_TRACES_SAMPLER_ARG` | SDK defaults | SDK sampling. Database instrumentation selects 1% of queries before SDK sampling. |

_Source: D41; PLT-014–021._

_Status (2026-12-30), DEP-061:_ Bootstrap keys, defaults and file support are checked against the [operator reference](../operations.md#bootstrap-environment). Upgrade the chart and image together. A renamed variable causes startup to fail with the replacement name, and unknown prefixed variables produce startup warnings.

**DEP-062** (MUST) The bootstrap keys above configure the process. Runtime settings are stored in the database (PLT-017, D41).

**DEP-063** (MUST NOT) [P1, D41] The core **MUST NOT** read or write a bootstrap configuration file or accept command-line bootstrap overrides.

**DEP-064** (MUST) Seeded values (`BONNYREAD_OIDC_SEED`, bootstrap owner, Helm `auth.*`) are applied only when the corresponding database rows do not exist; later edits in the UI win.

### Optional tracker proxy and torrent VPN

**DEP-065** (MUST) The chart can run an authenticated tracker proxy independently of the core release. The proxy denies private, loopback, link-local, cluster, tailnet and operator-specified destinations after resolution. Bonnyread stores its proxy settings through the outbound settings UI (D43, D46).

**DEP-066** (MUST) The chart can bundle one qBittorrent replica with a dedicated state claim, Secret-backed Web API credentials and the same downloads path as Bonnyread. The proxy and qBittorrent are off by default and can be enabled independently (D46).

**DEP-067** (MUST) The optional qBittorrent VPN shares the client’s pod network namespace and uses a named Tailscale exit node. A firewall installed before the client starts blocks ordinary IPv4 and IPv6 egress, including DNS. Only replies to connections initiated by configured cluster addresses on the Web API port can use the ordinary network from the client. Tailscale authenticates from a Secret and persists its device state (D46).

### Storage

**DEP-070** (MUST) Media roots and download paths are mounted at identical paths on every node (D14). Each root folder has a `.bonnyread-root` marker containing its UUID; a node-scoped health check verifies it on every node, and imports re-check it before writing.

**DEP-071** (MUST) The extraction staging root **MUST** be on the same filesystem as each library root it serves (default `<root>/.bonnyread-staging`, configurable per root), so staged files move into the library by rename. _Source: A5; design/downloads.md; design/import.md._

**DEP-072** (MUST) When hardlink or reflink imports are wanted (seeding torrents), the download paths **MUST** be on the same filesystem as the library roots. Otherwise imports fall back to copying; the fallback is shown in the import plan preview and raised as a health issue, never applied silently. In Kubernetes this means one RWX volume holding media, downloads and staging (as sub-paths); separate PVCs are separate filesystems.

**DEP-073** (MUST) Health checks cover, per node: for each (download client, root folder) pair, a test hardlink and reflink at start-up and daily, reporting which transfer methods are available; each root's marker, mount and writability; free space in `BONNYREAD_STATE_DIR` temp and each staging root; SQLite on a network filesystem (DEP-017).

**DEP-074** (MUST) `BONNYREAD_STATE_DIR` is node-local and holds the lock file, the plug-in compilation cache, temp files and extraction scratch space not placed on a staging root.

**DEP-075** (MUST) Data directory defaults and layout (single node; in HA only `cache/` and `state/` are used, and they are disposable):

| OS / mode | `BONNYREAD_DATA_DIR` |
|---|---|
| Linux system service | `/var/lib/bonnyread` |
| Linux user unit (AppImage) | `$XDG_DATA_HOME/bonnyread` |
| macOS agent / daemon | `~/Library/Application Support/bonnyread` / `/Library/Application Support/bonnyread` |
| Windows | `%ProgramData%\bonnyread` |
| Container | `/data` |

```
<data>/
  bonnyread.db (+ -wal, -shm)      SQLite only
  bonnyread.lock                   SQLite only
  run/bonnyread.sock               local endpoint (Unix), 0660 service account:bonnyread
  tls/                             self-signed cert and key, 0600
  cache/                           images and metadata cache (disposable)
  backups/                         SQLite backups, including pre-migration snapshots
  restore-pending/                 staged restore (DEP-083)
  logs/                            optional rotating log file (desktop)
  state/                           BONNYREAD_STATE_DIR default
```

Fetched indexer definitions, PCD data and plug-ins are in the database, not in the data directory (A2).

### Backups

**DEP-080** (MUST) [Outside P1 for SQLite backup and restore work, D35] On SQLite the core makes backups with `VACUUM INTO`, packaged as `bonnyread-<version>-<timestamp>.tar.zst` with `manifest.json` (app version, schema version, dialect, created at, node). Kinds: scheduled (weekly by default), manual, and pre-migration. A configurable retention count applies; the directory defaults to `<data>/backups`.

**DEP-081** (MUST) [Outside P1 for SQLite backup and restore work, D35] Backup archives **MAY** be encrypted with a passphrase (age, scrypt recipient). The UI states that unencrypted archives contain every stored secret in plaintext. _Source: B10; D20 (D16 amended)._

**DEP-082** (MUST) A **sanitised export** strips all secrets and is labelled as not restorable without re-entering them. It is meant for sharing configurations and bug reports.

**DEP-083** (MUST) [Outside P1 for SQLite backup and restore work, D35] Restore is staged: select or upload an archive; validate the manifest (dialect, and schema version ≤ the binary's); extract to `<data>/restore-pending/`; run `PRAGMA integrity_check`; restart. At the next startup the core swaps files before opening the database, keeps the replaced database as `pre-restore-<timestamp>.db`, then applies newer migrations normally.

**DEP-084** (MUST) On PostgreSQL the operator's tooling (PITR, `pg_dump`, CloudNativePG backups) is responsible, and the P1 operator guide covers backup and restore. A health issue is raised until an admin sets the "external backups configured" acknowledgement.

The P1 operator guide **MUST** cover PostgreSQL backup and restore and be rehearsed on a throwaway cluster (D35). _Status (2026-12-29):_ built and rehearsed ([#404](https://github.com/gpdl49/bonnyread/pull/404)); see the [operator guide](../operations.md).

**DEP-085** (MUST) `bonnyread db export` / `db import` (also available as a job and API action) stream all entities in dependency order as NDJSON inside the same archive format, for any dialect. `db copy` (DEP-020) uses the same code.

### Upgrades

**DEP-090** (MUST) There is no self-updater (D16). Upgrades replace the binary through the package manager, the installer, a new image tag or a Helm upgrade. The desktop installer upgrades app and core together (DEP-030).

**DEP-091** (MUST) Schema changes are expand/contract with N-1 compatibility (A7), subject to pre-release D25 exceptions: release N may only add (tables, nullable or defaulted columns, indexes); removals and tightening happen in a later release once no supported binary uses the old shape. Compatibility uses the Atlas revision markers (PLT-009).

**DEP-092** (MUST) Bonnyread and River migrations run under a shared deployment migration gate and take a migration lock (`pg_advisory_lock` on PostgreSQL; the SQLite `flock` suffices). With `BONNYREAD_MIGRATE=auto`, a node applies pending Bonnyread and River migrations at startup. With `BONNYREAD_MIGRATE=off` and pending migrations required by the binary, the node is not ready and logs the reason.

**DEP-093** (MUST) [Outside P1 for SQLite backup and restore work, D35] On SQLite, before applying migrations the core runs `PRAGMA quick_check` and writes a pre-migration backup (`backups/pre-<version>-<timestamp>.db` via `VACUUM INTO`). On PostgreSQL it logs that the operator's backup is the safety net.

**DEP-094** (MUST) [P2, D36] HA rolling upgrades move one release at a time: the Helm hook migrates the schema to N+1 while N pods run, then pods roll to N+1. Skipping releases requires stopping all pods first. Mixed node versions raise a health warning. Single-node installs **MAY** skip releases; migrations apply in order.

**DEP-095** (MUST) Downgrade is not supported other than by restoring a pre-migration backup (SQLite) or the operator's backup (PostgreSQL).

## Flows

### F1. Desktop install (Windows, after P1, D35)

1. `bonnyread-setup.exe` (NSIS, per-machine, UAC). `NSIS_HOOK_POSTINSTALL` runs `service install --data "%ProgramData%\bonnyread" --grant-pairing <SID>` and starts the service.
2. The core reads environment settings, migrates, and opens the named pipe. The desktop database is undecided (D35).
3. The app pairs over the pipe and creates the Owner (`11-api-and-clients.md` F1).
4. Failure: port 7979 in use → the service logs the error and exits non-zero; the app reports "service failed to start" with the log tail and a link to change `BONNYREAD_HTTP_ADDR`.

### F2. Kubernetes HA install and upgrade (P2, D36)

1. `helm install` with `replicaCount: 3`, `database.driver: postgres`, `database.existingSecret`, a media volume and `auth.bootstrapOwner.oidcGroup: media-admins`.
2. The pre-install Job runs `bonnyread migrate up` under the advisory lock.
3. Pods start with `BONNYREAD_MIGRATE=off`; `/readyz` turns true after the database check and LISTEN subscription. The post-install hook creates the Metrics scraper key for the PodMonitor and ServiceMonitor.
4. The first member of `media-admins` to sign in with OIDC becomes Owner.
5. Upgrade N → N+1: the pre-upgrade Job applies expand migrations; N pods keep working (DEP-091); pods roll one at a time with `preStop` 5 s, readiness drain and SSE `retry`.
6. Failure: the migration Job fails → Helm aborts the upgrade; N pods keep running on the unchanged schema.

### F3. Copying a development SQLite database to PostgreSQL (outside P1, D35)

1. Stop the single node. Provision PostgreSQL ≥ 15 and run `bonnyread migrate up` against it.
2. `bonnyread db copy --from sqlite:/data/bonnyread.db --to postgres:<dsn>`; it verifies row counts.
3. Set `BONNYREAD_DB_DSN` to the PostgreSQL DSN and start. Scale up only after media, downloads and staging are on shared storage per DEP-070–DEP-072.
4. Failure: copy target not empty → abort without writing.

## Non-goals

| Excluded | Reason |
|---|---|
| Self-updater | Deferred (D16) |
| MySQL/MariaDB, SQL Server | D20, D13 |
| PgBouncer transaction/statement pooling | Breaks LISTEN and session semantics (A4) |
| PUID/PGID root entrypoints (Profilarr, Kapowarr, Cleanuparr) | The image never starts as root |
| Per-app tray programs, Inno Setup, firewall COM, `RegisterUrl` | One Tauri app and one `service` subcommand |
| Tauri sidecar core | The server must outlive the app (DEP-030) |
| Kubernetes `Lease` objects and RBAC | Leases are in the database (A1) |
| Sticky sessions | All session state is in the database |
| Shared RWX data volume in HA | A2 |
| App-managed physical PostgreSQL backups | Operator responsibility (DEP-084) |
| SQLite on network filesystems | Locking is unreliable (DEP-017) |
| Declarative provisioning of entities (GitOps) | After P1 [OPN-067]; configuration follows D41 |

## Traceability

| Reference | Preserved | Changed (D19) |
|---|---|---|
| Sonarr/Radarr/Lidarr forks, Prowlarr, Jackett | Windows service, tray, Linux packages, Docker, sub-path hosting (O11) | One `service` subcommand and one Tauri app; NSIS via Tauri; no self-updater; no telemetry |
| Unpackerr | Metrics endpoint | Admin listener with a `metrics:read` credential; per-node and cluster metrics split |
| autobrr | Separate metrics server | Same authoriser instead of htpasswd |
| Profilarr | Staged restore; sanitised backups | Optional encrypted archives; logical export and `db copy` |
| Profilarr, Kapowarr, Cleanuparr | — | PUID/PGID root entrypoint replaced by a non-root image |
| Sonarr/Radarr | Hardlink-on-import for seeding; copy fallback | Co-location is a stated requirement with health checks; reflink tried first |
