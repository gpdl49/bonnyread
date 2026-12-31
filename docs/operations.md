# Run Bonnyread on Kubernetes

Use one Bonnyread replica and PostgreSQL 15 or later for P1. Start with a test library and a separate download client. The [chart reference](../charts/bonnyread/README.md) covers the Helm values and the chart's Kubernetes requirements.

## Chart validation

The [Chart workflow](../.github/workflows/chart.yaml) runs on pushes to `main` and on pull requests that change the workflow, `charts/**`, the NZBFast qualification manifest, `scripts/check-chart`, `scripts/qualify-nzbfast.py` or this guide. Pull requests that change `renovate.json` also trigger it. The workflow can be run manually. It checks rendered manifests and runs the chart and operator rehearsals in disposable kind clusters.

## 1. Prepare storage and credentials

Give downloads, movies and TV separate directories, such as `/media/downloads`, `/media/movies` and `/media/tv`. For hardlinks and atomic moves, create these under **one filesystem mounted once in Bonnyread**. Mounting each directory as a separate volume can prevent linking even on the same storage server. Bonnyread stages extracted files under `<downloads>/.bonnyread-staging`, so keep downloads and libraries together if you want staged files to move by rename. NZBFast unpacks its own downloads. Across filesystems, imports fall back to verified copies. Allow room for both copies and for extraction. Before enabling grabs, check free space on each filesystem and test reads, writes, and a hardlink or rename as the workload user. Check the resulting file from the media server too. See [ARC-058](spec/01-architecture.md#10-storage-assumptions), [DEP-071 and DEP-073](spec/13-deployment.md#storage), [DLD-025](spec/05-downloads.md) and [IMP-056](spec/06-import.md).

Bundled NZBFast and Bonnyread run as UID and GID 65532 by default. Give them write and traverse access on downloads and give Bonnyread write and traverse access on the library directories. Give the media server traverse and read access, for example through a shared group and a read-only mount. If the external downloader uses another UID, arrange a shared group or ACL and check permissions on **files it creates**. A hardlink shares ownership and mode with its source. Fix ownership or ACLs on the storage server when it controls permissions. The Owner’s root-folder API (`GET /api/v1/root-folders`) reports `platform.root_unavailable` with reason `root_not_writable` for a readable, marked root without write permission. Fix the permissions and check that the issue clears before using the root.

With external NZBFast, set `nzbfast.url` and mount the same completed files in Bonnyread. If NZBFast reports `/incoming` and Bonnyread mounts those files at `/media/downloads`, add that remote-to-local pair for NZBFast in **Remote path mappings**. Check that the client reports its actual completed path and that Bonnyread can open the mapped file.

Create the Secrets in the release namespace before installing. Supply credentials through your secret manager or private files.

| Secret | Key | Used for |
|---|---|---|
| `bonnyread-secrets` | `indexer-key`, `nzbfast-key`, `owner-password` | Indexer, NZBFast API, first Owner. Refer to it with `secrets.existingSecret`. Use the external client's existing API key when connecting to it. |
| `news-servers` | `config.json` | Bundled NZBFast only. Refer to it with `nzbfast.bundled.serversSecret`. |
| `bonnyread-database` | `dsn` | Existing PostgreSQL. Refer to it with `database.existingSecret`. The role needs to own the application schema and run migrations. |
| `bonnyread-db-app` | `uri` | Created by CloudNativePG for a release named `bonnyread`. The chart selects it automatically. |

## 2. Install and sign in

Prepare a Helm values file. Start with the [bundled example](../charts/bonnyread/ci/bundled-values.yaml) or the [external database and client example](../charts/bonnyread/ci/postgres-ha-values.yaml). Choose an immutable Bonnyread image, your indexer URL, the Owner username, the media claims and paths, and `publicOrigin` matching the browser URL including its port if present. Set `replicaCount: 1`. Omit the external example’s optional metrics, ingress and network policy sections unless your cluster is set up for them. With bundled NZBFast, enable `nzbfast.bundled.enabled` and set its download volume to the media volume containing the download directory. With external NZBFast, disable bundling and set `nzbfast.url`. Either client choice works with either database choice.

For CloudNativePG, first install its operator and set `database.cnpg.enabled: true`. For a DSN Secret, leave that option disabled. See the [chart reference](../charts/bonnyread/README.md) for Secret key overrides, PgBouncer and the bundled news-server configuration.

Set `release` to the Helm release name, `namespace` to the existing namespace, `chart` to the chart directory and `values_file` to your prepared file. Check the current Kubernetes context. The examples use fish and assume your variables are set in that shell.

<!-- rehearse: install -->
```fish
helm install "$release" "$chart" --namespace "$namespace" -f "$values_file" --wait=legacy --timeout=5m
```

Open the app through your configured ingress or a loopback port-forward on that origin. Sign in with the bootstrap Owner, enrol TOTP when prompted, and keep the recovery codes in private storage. Check **Health**, the registered movie and TV roots, and the NZBFast connection. Keep the library's `.bonnyread-root` marker files with the library.

### Reset an Owner password

Run the command from your operator shell. The image runs the binary directly through container exec. For Docker set `container` to the running container name. For Kubernetes set `namespace` and `deployment` to the Bonnyread namespace and Deployment name.

- Docker — `docker exec -it "$container" /bonnyread admin reset-password`
- Kubernetes — `kubectl -n "$namespace" exec -it "deployment/$deployment" -c bonnyread -- /bonnyread admin reset-password`

Enter the new password twice. If more than one enabled human Owner exists, the command lists their names. Rerun with `--username NAME`. For non-interactive use, pass `--password-file PATH` for a private file inside the container, or drop `-t` and pipe a private file from your shell.

- Docker — `docker exec -i "$container" /bonnyread admin reset-password --password-file - < "$password_file"`
- Kubernetes — `kubectl -n "$namespace" exec -i "deployment/$deployment" -c bonnyread -- /bonnyread admin reset-password --password-file - < "$password_file"`

PostgreSQL connects directly to the configured database. For a running SQLite development container, set `BONNYREAD_LOCAL_ENDPOINT=default` when creating it, for example with `docker run -e BONNYREAD_LOCAL_ENDPOINT=default`. The state directory and its ancestors must meet the local endpoint's ownership and write-permission checks. With the SQLite core stopped, run the command against its state directory directly.

The reset uses the offline password policy, revokes the selected Owner's sessions and paired devices, and records an audit event under `cli`. Two-step verification still applies when enrolled. An active username-wide lockout is cleared. IP-based limits still expire on their usual schedule.

## 3. Back up PostgreSQL

Pause new grabs and NZBFast activity for a backup you can line up with media and downloader state. Stop Bonnyread and wait for its pod to exit. Set `deployment` to the chart's Deployment name, normally `bonnyread` for that release name. Suspend GitOps reconciliation of this release during manual maintenance.

<!-- rehearse: stop -->
```fish
set -l pods (kubectl -n "$namespace" get pods -l "app.kubernetes.io/instance=$release,app.kubernetes.io/name=bonnyread,app.kubernetes.io/component notin (migrate,metrics-scraper)" -o name)
or exit 1
kubectl -n "$namespace" scale "deployment/$deployment" --replicas=0
or exit 1
if test (count $pods) -gt 0
    kubectl -n "$namespace" wait --for=delete $pods --timeout=120s
end
```

Use a private PostgreSQL client pod in the release namespace. It needs `pg_dump` and `pg_restore` at least as new as the server, and `DATABASE_URL` set from the connection URI's Secret key. This works for either database choice. Use the exact URI bytes, with no trailing newline, and connect directly to the writer. Set `backup_client` to the pod name and `backup_file` to a new path in private storage.

<!-- rehearse: dump -->
```fish
umask 077
kubectl -n "$namespace" exec "$backup_client" -- sh -ec 'exec pg_dump --dbname="$DATABASE_URL" --format=custom' > "$backup_file"
```

Keep the dump private. It includes account data and application credentials. Keep copies of Kubernetes Secrets, chart values and image identifiers separately. The dump excludes `/data/state` (ephemeral with PostgreSQL by default), NZBFast's state and history PVC, downloads, and library files, including the root markers. Protect those separately and note which copies match the backup time. Once the backup succeeds, start Bonnyread and wait for readiness before resuming the client.

<!-- rehearse: start -->
```fish
kubectl -n "$namespace" scale "deployment/$deployment" --replicas=1
and kubectl -n "$namespace" rollout status "deployment/$deployment" --timeout=180s
```

### CloudNativePG physical backup

For a cluster with a snapshot-capable CSI driver and snapshot controller, use a [CloudNativePG cold volume snapshot](https://cloudnative-pg.io/docs/1.29/appendixes/backup_volumesnapshot/). This method needs real snapshot storage. Configure the Cluster's `spec.backup.volumeSnapshot` with its snapshot class and retain the snapshots independently of the Cluster. With Bonnyread stopped, create a CloudNativePG `Backup` in the database namespace pointing to that Cluster with `method: volumeSnapshot`, `target: primary` and `online: false`. Wait for the Backup to complete and record the ready snapshots, including the WAL snapshot if WAL has a separate volume. Snapshot restore creates a **new** [CloudNativePG Cluster](https://cloudnative-pg.io/docs/1.29/recovery/) using `bootstrap.recovery.volumeSnapshots`. Match the PostgreSQL major version and storage settings, including any separate WAL volume. Set the recovery database and owner to `bonnyread` for a database created by this chart. Wait for a writable primary and check the new app Secret before connecting Bonnyread.

## 4. Upgrade or roll back

Take a pre-upgrade backup and save the matching chart, values and image. Keep the release name, media mounts and database target. Stop Bonnyread as above, set `values_file` to the complete values for the upgrade, and run the upgrade. Helm starts the replica again. On the first bundled PostgreSQL install the app migrates at startup. On upgrades a Helm hook applies pending schema migrations before the workload rolls. The external database uses a migration hook on install too. A failed hook stops the upgrade. Check the migration state before restarting an old image.

<!-- rehearse: upgrade -->
```fish
helm upgrade "$release" "$chart" --namespace "$namespace" -f "$values_file" --wait=legacy --timeout=5m
```

Sign in and check the app settings and root folders. Database-backed edits survive the upgrade (DEP-064). Helm values still control deployment settings and supply initial seeds.

If the previous image supports the resulting database and job schemas, stop Bonnyread and use the saved Helm revision. Set `previous_revision` to that revision.

<!-- rehearse: rollback -->
```fish
helm rollback "$release" "$previous_revision" --namespace "$namespace" --wait=legacy --timeout=5m
```

If a migration made either schema incompatible, follow step 5 with the pre-upgrade backup and the matching chart and image. Helm rollback restores manifests. The old app can refuse to start against the upgraded database.

## 5. Restore and reconcile

Pause the client, stop Bonnyread and preserve the current database and files separately. Create a fresh empty database owned by the app role. Set `restore_client` to a private PostgreSQL client pod configured for that **new** database and verify its target before restoring. For physical recovery use the new CloudNativePG primary from step 3 instead.

<!-- rehearse: restore -->
```fish
kubectl -n "$namespace" exec -i "$restore_client" -- sh -ec 'exec pg_restore --dbname="$DATABASE_URL" --no-owner --no-privileges --exit-on-error --single-transaction' < "$backup_file"
```

Before starting the recovery release, set both of these chart environment entries under `extraEnv`. Leave them in place until you have verified the result.

```yaml
extraEnv:
  - name: BONNYREAD_NZBFAST_REMOVE_COMPLETED
    value: "false"
  - name: BONNYREAD_NZBFAST_REMOVE_FAILED
    value: "false"
```

Before starting, compare the library and NZBFast queue/history with your backup record. Keep a separate copy of any source you need to preserve. The settings above disable NZBFast cleanup requests. Movie and episode import placement can still move or unlink a verified source as part of import.

For an existing PostgreSQL install, create a new DSN Secret for the recovered database. Update `database.existingSecret` in the saved values and confirm that the image in those values matches the backup. Run the upgrade command with those values so the migration hook and app both connect to the restored database. With a chart-managed CloudNativePG Cluster, leave the old release stopped and intact, and install a recovery release using the new Cluster's app Secret (`database.existingSecret` with `database.dsnKey: uri`). Reuse the intended media paths and downloader connection. Switching off the chart-owned Cluster in the old release can remove that Cluster. Check readiness, Owner sign-in, settings, root markers and the library.

- A pending job present in the backup can resume using its recorded client ID or submission marker. If the client finished while Bonnyread was stopped, keep the matching history and completed files so it can observe the result.
- A grab made after the backup has no corresponding job in the restored database. Keep its client entry and files while you check. If it already made it into the library, run a scan from **Library scans** to reconcile the file in place. Review unmatched files before adopting them. For a completed file still outside the library, verify the title and destination. If you place the file yourself, copy it to the intended library path only after checking for an existing copy or conflicting file. Then scan the library and verify the match.
- If Activity shows a missing source, changed root marker, or destination conflict, compare the existing file and its intended path before retrying. Keep the verified library copy, rescan it if its record is missing, and recover a missing source from storage backup if needed. Verify there is one intended library file and record before resuming normal grabs or re-enabling NZBFast cleanup.

## Tracker proxy and torrent VPN

Use the [Sinkhole proxy and Centerpoint VPN values](../charts/bonnyread/README.md#tracker-proxy-on-sinkhole) and the listed Secrets. For the Sinkhole release, confirm the operator reports the proxy’s MagicDNS name. The Bonnyread pod needs DNS and a route to that name, or a Centerpoint Tailscale operator egress Service targeting it with `tailscale.com/tailnet-fqdn` and TCP port 3128. In Bonnyread open **Settings → Proxies and solvers → Add proxy**, choose **HTTP CONNECT**, and enter `http://tracker-proxy.example.ts.net:3128` or the reachable egress Service URL. Enter the credentials separately. Select **Use as the default proxy** and leave just **Trackers** selected, or assign the proxy to individual indexers. Settings are saved in the database (D43). After changing the proxy’s Secret, restart the proxy Deployment to reread its user records and update the saved credentials in Bonnyread. Restart the qBittorrent Deployment after changing Web API credentials or the Tailscale auth Secret. Tailscale uses the Secret when login is required and reuses an authenticated device from its state claim. [Tailscale operator cluster egress](https://tailscale.com/docs/kubernetes-operator/egress)

In the tailnet policy:

- Define `tagOwners` for the Sinkhole proxy tag and Centerpoint egress tag, for example `tag:tracker-proxy` and `tag:centerpoint-egress`, and allow the responsible operators' tags to assign them. Grant TCP 3128 from the tailnet identity that actually carries Bonnyread’s traffic to `tag:tracker-proxy`. With a Tailscale operator egress Service, this source is its proxy device.
- Define `tag:bonnyread-torrents` and allow the qBittorrent OAuth client or auth-key administrator to use it. Enable the Mullvad add-on and grant the tag the Mullvad node attribute using `"nodeAttrs": [{"target": ["tag:bonnyread-torrents"], "attr": ["mullvad"]}]`. For a self-managed exit node, grant the tag access to the required internet routes with `autogroup:internet` and approve the node. [Mullvad exit nodes](https://tailscale.com/docs/features/exit-nodes/mullvad-exit-nodes) · [Tailnet policy syntax](https://tailscale.com/docs/reference/syntax/policy-file)

The VPN keeps qBittorrent's DNS on the tunnel by using public resolver addresses in the qBittorrent container. The control-plane sidecar uses the pod's usual DNS. Set all pod, Service and kubelet source ranges needed for the Web API under `clusterCIDRs`, for both address families where enabled. The only use of those routes by the client is to answer initiated Web API connections. On every sidecar start, Tailscale loads the saved device or logs in, then applies the configured exit node by name or IP. It retries if the name is not yet available. Torrent traffic stays blocked while startup preferences are being applied and when an exit node is offline or disconnected. The Web API Service remains available while the sidecar retries or restarts. Use the sidecar logs and `kubectl exec deployment/"$qbit_deployment" -c tailscale -- cat /tmp/bonnyread-vpn-status` to see the last startup result. Use `tailscale status` in the sidecar to see the current connection. Mullvad removed port forwarding, so unsolicited incoming peers cannot connect through that exit. Outbound peer connections can still upload, but fewer peers may be reachable for seeding. [Mullvad port forwarding](https://mullvad.net/en/blog/removing-the-support-for-forwarded-ports)

The kind rehearsals use a disposable Headscale server and a local relay, kernel TUN devices, and synthetic listeners for the connected case. The disconnected cases also run with no control server. Verify a real Mullvad exit before allowing downloads. From the qBittorrent container, query the public IP and compare it with the selected exit. Then clear the exit selection while the torrent client is idle and repeat the query. The sidecar applies the chart’s exit again on restart, so leave it running during this check. It should fail while the Web API remains reachable. Restore the configured exit node and repeat the positive check. Set `namespace`, `qbit_deployment` and `exit_node` to your actual names.

```fish
kubectl -n "$namespace" exec deployment/"$qbit_deployment" -c qbittorrent -- curl -fsS --noproxy '*' --max-time 10 https://am.i.mullvad.net/ip
kubectl -n "$namespace" exec deployment/"$qbit_deployment" -c tailscale -- tailscale set --exit-node=
kubectl -n "$namespace" exec deployment/"$qbit_deployment" -c qbittorrent -- curl -fsS --noproxy '*' --max-time 10 https://am.i.mullvad.net/ip
kubectl -n "$namespace" exec deployment/"$qbit_deployment" -c tailscale -- tailscale set --exit-node="$exit_node"
```

## Bootstrap environment

Bonnyread reads these keys and built-in defaults at startup. Helm and the
container image set deployment defaults where indicated. Direct environment
variables and their file forms are mutually exclusive, even if one is empty.
Secret files must exist and contain a value. Trailing line endings are removed.
OpenTelemetry uses the standard [OpenTelemetry environment variables](spec/13-deployment.md#bootstrap-configuration).

Set `BONNYREAD_BASE_URL` to the full browser-facing URL. For example,
`https://media.example.org/bonnyread` sets the origin and the mount path
together. When upgrading across the naming change, upgrade the chart and image
together and replace any retired names in `extraEnv`. Startup errors identify
the replacement names. Rollback requires the corresponding chart and image.

On shutdown, running imports get up to 25 seconds to finish. Docker stops a
container after 10 seconds by default, so set `stop_grace_period: 30s` in
Compose or `--stop-timeout 30` for `docker run`. The Helm chart already sets
matching values. An import that is cut off resumes after the restart.

<!-- bootstrap reference -->
| Variable | Default | Secret | File support | Description |
| --- | --- | --- | --- | --- |
| `BONNYREAD_ADMIN_ADDR` | Empty | false | — | Optional admin HTTP listener. |
| `BONNYREAD_ADOPTION_ROOTS` | Empty | false | — | OS-separated list of additional writable library roots. |
| `BONNYREAD_ALLOW_SCRIPTS` | `true` | false | — | Allow script notification targets. |
| `BONNYREAD_ARGON2_MEMORY_KIB` | `65536` | false | — | Password hashing memory in KiB, at least 19456. |
| `BONNYREAD_ARGON2_PARALLELISM` | `2` | false | — | Password hashing lanes. |
| `BONNYREAD_ARGON2_TIME` | `3` | false | — | Password hashing iterations, at least 2. |
| `BONNYREAD_AUDIT_RETENTION_DAYS` | `180` | false | — | Audit retention in days, at least 7. |
| `BONNYREAD_BACKUP_DIR` | Empty | false | — | Archive directory. Defaults to the backups directory under the state directory. |
| `BONNYREAD_BACKUP_IMPORT_MAX_BYTES` | `68719476736` | false | — | Maximum logical archive upload size in bytes. |
| `BONNYREAD_BACKUP_INTERVAL` | Empty | false | — | Interval between automatic SQLite backups. Empty disables scheduling. |
| `BONNYREAD_BACKUP_MAX_AGE` | Empty | false | — | Maximum automatic backup age. Empty disables this age check. |
| `BONNYREAD_BACKUP_PASSPHRASE` | Empty | true | `BONNYREAD_BACKUP_PASSPHRASE_FILE` | Passphrase for encrypted backups. |
| `BONNYREAD_BASE_URL` | `http://127.0.0.1:7979` | false | — | External HTTP or HTTPS URL, including the optional mount path. |
| `BONNYREAD_BLACKHOLE_NAMESPACE_ID` | Empty | false | — | Torrent blackhole filesystem namespace UUID. |
| `BONNYREAD_BLACKHOLE_NODE_ID` | Empty | false | — | Torrent blackhole node UUID. |
| `BONNYREAD_BOOTSTRAP_OWNER_OIDC_GROUP` | Empty | false | — | OIDC group whose first signing-in member becomes Owner. |
| `BONNYREAD_BOOTSTRAP_OWNER_PASSWORD` | Empty | true | `BONNYREAD_BOOTSTRAP_OWNER_PASSWORD_FILE` | Initial Owner password. Set only the _FILE form. |
| `BONNYREAD_BOOTSTRAP_OWNER_USERNAME` | Empty | false | — | Initial Owner username. |
| `BONNYREAD_DATA_DIR` | `.` | false | — | Installation data directory. The image sets /data. |
| `BONNYREAD_DB_DSN` | Empty | true | `BONNYREAD_DB_DSN_FILE` | PostgreSQL connection URL. Helm supplies it. Empty selects development SQLite. |
| `BONNYREAD_DB_LISTEN_DSN` | Empty | true | `BONNYREAD_DB_LISTEN_DSN_FILE` | Direct or session-pooled PostgreSQL connection URL for LISTEN. Empty uses the main DSN. |
| `BONNYREAD_DB_MAX_CONNS` | `20` | false | — | Maximum connections in the main PostgreSQL pool. At least 4 when it also serves LISTEN sessions, or 2 with a separate LISTEN pool. |
| `BONNYREAD_DOWNLOAD_DIR` | Empty | false | — | Download directory. Empty uses the downloads directory under the state directory. |
| `BONNYREAD_DOWNLOAD_UNRESOLVED_AFTER` | `1h` | false | — | Time before unresolved downloads or pending cleanup raise a health issue. |
| `BONNYREAD_HTTP_ADDR` | `127.0.0.1:7979` | false | — | Main HTTP listener. The image sets 0.0.0.0:7979. |
| `BONNYREAD_INDEXER_KEY` | Empty | true | `BONNYREAD_INDEXER_KEY_FILE` | Bootstrap indexer API key. |
| `BONNYREAD_INDEXER_URL` | Empty | false | — | Bootstrap indexer URL. |
| `BONNYREAD_LIBRARY_DIR` | Empty | false | — | Initial movie library directory. |
| `BONNYREAD_LOCAL_ENDPOINT` | Empty | false | — | Local pairing socket or pipe. Use default for the OS default endpoint. |
| `BONNYREAD_LOCAL_PAIRING_PRINCIPALS` | Empty | false | — | Comma-separated OS principals granted local pairing access. |
| `BONNYREAD_LOG_FILE` | Empty | false | — | Optional additional process log file. |
| `BONNYREAD_LOG_FORMAT` | Empty | false | — | Log format. Empty selects text on a terminal and JSON otherwise. |
| `BONNYREAD_LOG_LEVEL` | `info` | false | — | Minimum log level. |
| `BONNYREAD_MIGRATE` | `auto` | false | — | Startup database migrations (auto or off). |
| `BONNYREAD_NODE_ID` | Empty | false | — | Stable node ID. Empty derives an ID from the host or uses the local fallback. |
| `BONNYREAD_NZBFAST_KEY` | Empty | true | `BONNYREAD_NZBFAST_KEY_FILE` | Bootstrap NZBFast API key. |
| `BONNYREAD_NZBFAST_REMOVE_COMPLETED` | `true` | false | — | Remove NZBFast data after successful import. |
| `BONNYREAD_NZBFAST_REMOVE_FAILED` | `true` | false | — | Remove NZBFast data after failure. |
| `BONNYREAD_NZBFAST_URL` | Empty | false | — | Bootstrap NZBFast URL. |
| `BONNYREAD_OIDC_SEED` | Empty | true | — | JSON array of OIDC providers to seed. Set clientSecretFile for each provider that needs a secret. |
| `BONNYREAD_PLUGINS_ALLOW` | `signed` | false | — | Third-party plug-in trust ceiling (none, signed or any). |
| `BONNYREAD_PLUGINS_MAX_MEMORY_MIB` | `256` | false | — | Maximum plug-in memory request in MiB. |
| `BONNYREAD_PPROF` | `false` | false | — | Enable authenticated debug profiles on the admin listener. |
| `BONNYREAD_PROFILE_DEFAULTS` | `true` | false | — | Load default profiles from the database. |
| `BONNYREAD_RADARR_PREVIEW_KEY` | Empty | true | `BONNYREAD_RADARR_PREVIEW_KEY_FILE` | Radarr settings preview API key. |
| `BONNYREAD_RADARR_PREVIEW_ORIGIN` | Empty | false | — | Radarr settings preview origin. |
| `BONNYREAD_READINESS_DRAIN` | `0s` | false | — | Time spent unready before shutdown. Helm sets 5s. |
| `BONNYREAD_ROLES` | `api,worker` | false | — | Comma-separated node roles. |
| `BONNYREAD_SETUP_URL_LOG` | `false` | false | — | Log the setup URL before the first Owner exists. The image enables this. |
| `BONNYREAD_SHUTDOWN_GRACE` | Empty | false | — | Time for running jobs after the readiness drain, followed by a fixed closing budget. Defaults to 25s (20s for the Windows service). Helm sets 17s. Zero skips the wait. |
| `BONNYREAD_SONARR_PREVIEW_KEY` | Empty | true | `BONNYREAD_SONARR_PREVIEW_KEY_FILE` | Sonarr settings preview API key. |
| `BONNYREAD_SONARR_PREVIEW_ORIGIN` | Empty | false | — | Sonarr settings preview origin. |
| `BONNYREAD_STATE_DIR` | Empty | false | — | Node-local state directory. Empty uses state under the data directory. |
| `BONNYREAD_TLS_CERT_FILE` | Empty | false | — | TLS certificate path for files mode. |
| `BONNYREAD_TLS_KEY_FILE` | Empty | true | — | TLS private key path for files mode. |
| `BONNYREAD_TLS_MODE` | Empty | false | — | Main listener TLS mode. Empty starts with TLS off and allows the desktop LAN toggle. |
| `BONNYREAD_TMDB_ORIGIN` | Empty | false | — | Override the TMDb service origin for fixtures. |
| `BONNYREAD_TRUSTED_PROXIES` | Empty | false | — | CIDRs and IPs allowed to supply forwarded headers. |
| `BONNYREAD_TVDB_ORIGIN` | Empty | false | — | Override the TVDB service origin for fixtures. |
| `BONNYREAD_TV_LIBRARY_DIR` | Empty | false | — | Initial TV library directory. |

<!-- end bootstrap reference -->
