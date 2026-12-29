# bonnyread

bonnyread is a single application, in development, that replaces the most-used *arr apps with one Go server and one set of clients.

**Status (2026-12-27):** Phase 1 implementation, before the first release. The server and browser client cover TV and movies:

- catalog, monitoring, wanted lists, backlog search, library scan and adoption;
- Newznab, Cardigann, native, RSS and IRC indexers, with automatic and interactive grabs, including TV season packs over Usenet;
- NZBFast, qBittorrent, Transmission, Deluge, rTorrent and a torrent blackhole;
- import, renaming, and PCD profile databases (Dictionarry by default); TV files are not upgraded yet (OPN-217);
- requests, issues, import lists, notifications, and OIDC, media-server and forward-auth sign-in.

There is also a Tauri desktop app, a Helm chart, a container image and headless packages. No release has been published (development images are built from `main`), and the desktop app and packages are unsigned. Music, books, comics and subtitle search are later phases. The [roadmap](docs/spec/14-roadmap.md) and [open items](docs/spec/15-open-items.md) list what Phase 1 still needs.

[Run it locally](#run-it-locally) describes a source build. [Packages](docs/packaging.md), the [Helm chart](charts/bonnyread/README.md) and the [desktop app](desktop/app/README.md) have their own pages.

## What it replaces

| Area | Reference apps |
|---|---|
| TV, movies | Sonarr, Radarr |
| Music | Lidarr |
| Books and audiobooks | Bookshelf (Readarr fork) |
| Comics | Kapowarr |
| Indexers | Prowlarr, Jackett, autobrr |
| Quality profiles and custom formats | Profilarr, Recyclarr |
| Requests | Seerr (Overseerr/Jellyseerr) |
| Subtitles | Bazarr |
| Download handling | Cleanuparr, Unpackerr |

The reference apps evolved over a decade into a set of separate services that sync with and poll each other. bonnyread keeps what they achieve but not how they achieve it: one data model, one pipeline and no inter-app sync layers. See [D19](docs/decisions.md).

Bonnyread drives external download clients. [D21](docs/decisions.md#d21-usenet-download-client-nzbfast-only) records NZBFast as its sole Usenet client.

## Shape

- A headless **Go core server** holds all business logic and exposes a REST API (`/api/v1`, OpenAPI), live events (SSE) and Prometheus metrics.
- **Clients** share a static SvelteKit UI built with Vite 8 and Rolldown. The core serves the web UI. The [desktop app](desktop/app/README.md) (Tauri) bundles the same UI. Mobile apps come later.
- **P1 deployment** is Helm on Kubernetes with PostgreSQL and one application replica. The chart defaults to PostgreSQL and can deploy NZBFast. See the [operations guide](docs/operations.md). SQLite is for development and tests. Multiple replicas are P2, while desktop, native packages and service installers are deferred. [Decisions D35–D39](docs/decisions.md#d35-p1-runs-on-kubernetes-with-postgresql).
- Bonnyread-owned data uses **ent** with Atlas migrations. **River** owns the durable job queue and its migrations. Profiles use the Profilarr/Dictionarry PCD format. Plug-ins are WebAssembly.

## Repository layout

| Path | Contents |
|---|---|
| [`docs/spec/`](docs/spec/) | **The specification.** Start at [`00-overview.md`](docs/spec/00-overview.md). |
| [`docs/decisions.md`](docs/decisions.md) | Architecture decisions D1–D33 and the reasoning behind each. |
| [`docs/design/`](docs/design/) | Design rationale per area, plus the consolidated design review ([`open-issues.md`](docs/design/open-issues.md)). |
| [`docs/analysis/`](docs/analysis/) | Analysis of each reference app, and the cross-app [comparison](docs/analysis/comparison.md). |
| [`docs/verification/`](docs/verification/) | Independent verification of the analysis claims. |
| `cmd/`, `internal/` | The Go server and CLI (`cmd/bonnyread`), the test fixture provider (`cmd/fixture`) and their packages. |
| `api/` | The OpenAPI contract: source in `api/openapi/`, published bundle in `api/openapi.yaml`. |
| [`web/`](web/README.md) | The SvelteKit client. |
| `desktop/` | The [desktop app](desktop/app/README.md) and the [local pairing client](desktop/local-pairing/README.md). |
| [`charts/bonnyread/`](charts/bonnyread/README.md) | The Helm chart. |
| `build/`, `scripts/` | Packaging, and the check and maintenance scripts. |
| `sdk/`, `plugins/` | The plug-in SDK and an example plug-in. |
| `submodules/` | The reference apps' source code, as git submodules, used for analysis only. |

To fetch the reference sources:

```sh
git submodule update --init
```

For a shallow clone of the reference submodules:

```sh
git submodule update --init --depth 1
```

## License

[AGPL-3.0](LICENSE). The reference apps keep their own licenses; see [`docs/analysis/comparison.md`](docs/analysis/comparison.md) §5.4 and [D5](docs/decisions.md).

## Run it locally

Build the browser client with Node 24 LTS and the service with Go 1.27.

```fish
npm --prefix web ci
npm --prefix web run build
go build -tags webui -o /tmp/bonnyread ./cmd/bonnyread
go build -o /tmp/bonnyread-fixture ./cmd/fixture
```

Imports need `ffprobe` on the `PATH`. Without it they wait, and health reports
the missing tool (D31). The container image includes it.

### NZBFast qualification

D39 calls for a qualified version range, Renovate-triggered checks and a warning for versions above the range. The current adapter still checks for 1.11.0, which the isolated procedure below uses.

The original movie workflow, called "first-live" in the code and older
documents, is still the end-to-end check against a real NZBFast. It uses one
SQLite-backed Bonnyread process, one isolated NZBFast v1.11.0 instance, and
fixture metadata, Newznab and NNTP. The [first-live contract](docs/design/first-live.md)
and [handoff](docs/implementation-handoff.md) record its original scope. The
[Kubernetes rehearsal](docs/kubernetes-rehearsal.md) covers an offline manifest
preflight and an isolated smoke test.

Use a checksum-verified [NZBFast v1.11.0 release](https://github.com/nzbfast/nzbfast/releases/tag/v1.11.0)
to run it. The harness creates its own loopback
listeners, credentials, SQLite file, downloader state and media directories.

```fish
./scripts/qualify-nzbfast.py --nzbfast /absolute/path/to/nzbfast --bonnyread /tmp/bonnyread --fixture /tmp/bonnyread-fixture
```

### Configuration

Set the following environment variables. Only the state directory is needed to start: a fresh install without an indexer, download client or library still serves setup and first run, and health reports `indexer_not_configured`, `download_client_not_configured` and `library_not_configured` until they are added.

| Variable | Role |
| --- | --- |
| `BONNYREAD_DATA_DIR` | Optional data directory; the installed service sets it |
| `BONNYREAD_STATE_DIR` | Local state directory, default `<data>/state`, or `./state` without a data directory |
| `BONNYREAD_DOWNLOAD_DIR` | Dedicated NZBFast output root, mounted at the same absolute path in both processes. Default `<state>/downloads` |
| `BONNYREAD_LIBRARY_DIR` | Optional. Dedicated movie library root, separate from the download root; without it, add the library in first run |
| `BONNYREAD_BLACKHOLE_NODE_ID`, `BONNYREAD_BLACKHOLE_NAMESPACE_ID` | Optional overrides. Two different UUIDs that identify this node and its local filesystem for the torrent blackhole. By default the node UUID derives from the node ID and the namespace UUID is kept in `STATE_DIR/blackhole-namespace`. Never copy either to another node or a cloned volume. |
| `BONNYREAD_INDEXER_URL` | Optional. Origin of the bootstrap Newznab indexer, such as the fixture; set it together with the key file. Add other indexers in the UI |
| `BONNYREAD_INDEXER_KEY_FILE` | Optional. File containing that indexer's API key |
| `BONNYREAD_NZBFAST_URL` | Optional. Dedicated NZBFast HTTP origin; set it together with the key file |
| `BONNYREAD_NZBFAST_KEY_FILE` | Optional. File containing the dedicated downloader API key |
| `BONNYREAD_NZBFAST_REMOVE_COMPLETED` | Optional, default `true`. Remove the NZBFast history item and its downloaded data after the import |
| `BONNYREAD_NZBFAST_REMOVE_FAILED` | Optional, default `true`. Remove the NZBFast history item and its data after a failed download |
| `BOOTSTRAP_OWNER_USERNAME` | Initial Owner name, used on the first open |
| `BOOTSTRAP_OWNER_PASSWORD_FILE` | File containing the initial Owner password, used on the first open |
| `BONNYREAD_LISTEN` | Listen address, default `127.0.0.1:7979` |
| `BONNYREAD_PUBLIC_ORIGIN` | Browser origin used for cookie and same-origin checks, default `http://127.0.0.1:7979` |
| `BASE_URL` | Optional mount path under the browser origin |
| `TRUSTED_PROXIES` | CIDRs allowed to set forwarding and forward-auth headers, default none |
| `TLS_MODE`, `TLS_CERT_FILE`, `TLS_KEY_FILE` | TLS on the main listener, default off (DEP-061) |
| `LOCAL_ENDPOINT`, `LOCAL_PAIRING_PRINCIPALS` | Local endpoint for desktop pairing: `default` or a path, and the OS accounts that may pair. See the [HTTP API notes](internal/api/README.md#local-first-owner-pairing) |
| `SETUP_URL_LOG` | `true` logs the one-time setup URL while no Owner exists, default `false` |
| `BOOTSTRAP_OWNER_OIDC_GROUP`, `OIDC_SEED` | Unattended first Owner by OIDC group, and providers seeded at first start (DEP-061) |
| `BONNYREAD_ROLES` | Node roles, default `api,worker` |
| `BONNYREAD_PROFILE_DEFAULTS` | `false` skips linking the default profile database, default `true` |
| `BONNYREAD_AUDIT_RETENTION_DAYS` | Whole days that audit events are kept |
| `ALLOW_SCRIPTS`, `PLUGINS_ALLOW`, `PLUGINS_MAX_MEMORY_MIB` | Custom-script and plug-in limits (`docs/spec/12-platform.md`) |
| `BONNYREAD_NODE_ID` | Node name on node-scoped health issues, default the host name |
| `BONNYREAD_BACKUP_MAX_AGE` | Optional Go duration such as `192h`; enables a health warning when the newest `bonnyread-*.tar.zst` archive is older |
| `BONNYREAD_BACKUP_DIR` | Backup directory, default `<state>/backups` |
| `BONNYREAD_BACKUP_INTERVAL` | Interval between scheduled SQLite backups |
| `BONNYREAD_BACKUP_PASSPHRASE_FILE` | File with the passphrase that encrypts and opens `.tar.zst.age` archives |
| `BONNYREAD_BACKUP_IMPORT_MAX_BYTES` | Size limit for an uploaded backup archive |
| `BONNYREAD_ADMIN_ADDR` | Optional admin listener (DEP-011), for example `:9979`: `/metrics`, `/metrics/cluster` (both need `metrics:read`), `/livez`, `/readyz` |
| `BONNYREAD_PPROF` | `true` adds `/debug/pprof` to the admin listener; it requires a `system:manage` credential |
| `BONNYREAD_MIGRATE` | `auto` (default) migrates at startup; `off` never migrates and keeps the node live but not ready while migrations it needs are pending (DEP-092) |
| `BONNYREAD_READINESS_DRAIN` | Go duration `/readyz` fails after SIGTERM before shutdown, default `0s` (the Helm chart sets `5s`) |
| `BONNYREAD_DB_LISTEN_DSN` / `_FILE` | PostgreSQL connection for LISTEN sessions, default the main DSN; must be direct or session-pooled (DEP-018) |

`bonnyread migrate up` applies pending migrations without starting the core
(PostgreSQL under the advisory lock; SQLite behind the writer lock and a
pre-migration snapshot). `bonnyread admin create-service-account --preset
metrics` creates a Metrics scraper service account and prints its
non-expiring key; `--key-file` registers a supplied key instead and is
idempotent (the Helm hook uses it). It opens the database directly, so stop
a SQLite core first.

SQLite is locked to one writer process. To back up manually, stop the service
and run `bonnyread backup /absolute/path/to/backups/` or
`bonnyread backup /absolute/path/to/bonnyread-0.2.0-<timestamp>.tar.zst` with the
same state directory configured. Manual backups use the physical archive format
(PLT-109): a zstd tar containing `manifest.json` and `bonnyread.db`. The live
catalog stays `bonnyread.sqlite3` under the state directory; the archive member
name is intentionally decoupled for platform restore.

For raw single-file snapshots (VACUUM INTO to a `.sqlite3` or
`.db` path), pass that extension explicitly; use the extracted `bonnyread.db`
from an archive for platform-shaped restores, or stage the archive with the restore command described under "Restore".

Pending catalog migrations take a DEP-093 pre-migration snapshot automatically
at startup: `PRAGMA quick_check`, then `state/backups/pre-<migration>-<timestamp>.db`.

A health warning reports a failed last scheduled backup. After a shutdown that
did not complete, shown by `.unclean-shutdown` in the state directory, startup
runs `PRAGMA quick_check` and reports a failure as a health error. The file then
stays until a later start passes the check.

Run `./scripts/check` for gofmt, Go vet, race tests and compilation, and
`./scripts/check-api` for OpenAPI lint and bundle verification.

Check API compatibility and new catalog migrations locally with mise and Go.

```fish
git fetch origin main --tags
mise install
./scripts/check-api-compatibility
./scripts/check-migrations
```

The API check runs `oasdiff breaking --fail-on WARN` against the newest stable
release tag (`vMAJOR.MINOR.PATCH`). The script currently uses the
merge base with `origin/main` before a tag. D42 makes tags optional and
starts the API compatibility requirement at the first stable release. Both checks accept a base ref as their optional
first argument. It flattens `allOf` before comparing, and
`api/oasdiff-severity.txt` lowers new response enum values to info, because
ARC-051 requires clients to tolerate them.

The migration check allows additive SQL in both Atlas directories, including
new tables, simple indexes and new nullable or literal-defaulted columns.
Before the first stable release, a D25 exception starts with
`-- bonnyread: D25 <reason>` as the first nonblank line of the migration.
An exception allows the migration through lint and makes it incompatible with
older builds. Startup accepts unknown migrations only when they form a newer
suffix and each completed revision carries the expand-only marker. The
previous build must already contain this startup check for a rolling upgrade.

### Project metadata keys

Metadata sources can use API keys that the project registered (MET-086).
A build includes them only when the keys are supplied at build time, through
`-ldflags -X` into `internal/platform/projectkeys`. Source builds, CI builds and the
e2e suite have no project keys. Admins can then set their own key under
**Metadata sources**. Credential resolution uses the Admin's key first, then
the project key, and otherwise disables the source (MET-085). Keys and TheTVDB's
subscriber PIN are write-only. The API reports only whether they are
set and which origin is in use. Sanitised backups omit the `credentials` table.

`scripts/build-ldflags` prints the linker flags from `BONNYREAD_TVDB_API_KEY`
and `BONNYREAD_TMDB_API_KEY`. An unset or empty variable adds no flag. Use
the output only through command substitution, so the keys stay out of logs:

```fish
read -sx BONNYREAD_TVDB_API_KEY  # prompts without echoing; likewise for TMDb
go build -tags webui -ldflags (./scripts/build-ldflags) -o /tmp/bonnyread ./cmd/bonnyread
```

Only official release builds receive the project keys (D42). For those builds, set the build argument below and pass both keys as BuildKit secrets. The `Dockerfile`
mounts them only for the build step, so they never reach a build argument,
the image history or a layer other than the binary:

```fish
docker buildx build \
    --build-arg BONNYREAD_REQUIRE_PROJECT_KEYS=1 --no-cache-filter binary \
    --secret id=tvdb_api_key,env=BONNYREAD_TVDB_API_KEY \
    --secret id=tmdb_api_key,env=BONNYREAD_TMDB_API_KEY \
    -t bonnyread:release .
```

A release build fails if a key is missing. Without the build argument, the
image has no project keys, even if the secrets are passed. The project’s keys
are stored in GitHub Actions secrets. `.github/workflows/image.yaml` and
`packages.yaml` use them only for a pushed stable `vMAJOR.MINOR.PATCH` tag.
Images from `main` have none.

With a working TMDb credential, search for a movie by title on the dashboard
and choose **Monitor**. Any number of movies can be monitored.

Open **TV** on the dashboard to add a series to the catalog. Search by title
with a TMDb credential, or enter a TVDB series ID directly. A TVDB credential
is required to load the seasons and episodes. When a TMDb result has multiple
TVDB matches, select the correct series before adding it. Adding a series
catalogs its episodes without monitoring them or scheduling downloads.

Open a catalogued series to view seasons and episodes or refresh its TVDB
metadata. Refresh matches episodes by TVDB ID, so renumbering preserves
monitoring. The **Wanted episodes** list shows monitored episodes that have
finished airing and still need a file. Backlog searches grab them automatically,
from Newznab indexers and for standard series only; RSS and IRC cover movies
only (OPN-216). A search you start yourself leaves the choice to
you. The series page monitors the built-in HD slot (`tv-hd`), in the TV library
directory. Requests can use other TV slots.

Admins can test the key in use with the **Test** button under **Metadata
sources** (`POST /api/v1/metadata/credentials/{source}/test`). TheTVDB gets
a fresh `/login` with the resolved key and PIN. The result is `ok`,
`rejected`, `unreachable` or `not_configured`. Bonnyread stores `ok` and
`rejected` as the credential's validation status. A rejected key raises
the `metadata.source_degraded` health issue. A later `ok`, or a new key or
PIN, resolves it. TMDB is tested against its `/authentication` endpoint.

`BONNYREAD_TVDB_ORIGIN` and `BONNYREAD_TMDB_ORIGIN` replace TheTVDB's and
TMDB's API origins. They are **test-only**: the test suites use them to
reach fakes. Leave them unset in real
deployments. An override origin may resolve to a private address, which
the production origin may not.

### OpenTelemetry tracing

Tracing is off by default. Set `OTEL_EXPORTER_OTLP_ENDPOINT` to enable
export to an OpenTelemetry collector. The default protocol is
`http/protobuf`, which appends `/v1/traces` to the shared endpoint. Set
`OTEL_EXPORTER_OTLP_PROTOCOL=grpc` for a gRPC collector. The trace-specific
`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` and `OTEL_EXPORTER_OTLP_TRACES_PROTOCOL`
override their shared equivalents. Give the trace-specific HTTP endpoint
its full path.

The exporter reads the standard OTLP headers, timeout, compression and TLS
variables. `OTEL_SERVICE_NAME` overrides the default resource name
`bonnyread`, and `OTEL_TRACES_SAMPLER` and `OTEL_TRACES_SAMPLER_ARG` control
SDK sampling. Use the OpenTelemetry variable names directly.

API spans use OpenAPI operation IDs and route templates. Outbound spans
include the redacted destination origin. Clients can enable W3C
`traceparent` propagation for a specific origin in their HTTP policy.
Indexer and notification webhook clients default to propagation off.
River records `traceparent` in job metadata and links each attempt to the
enqueuing span. SQLite and PostgreSQL query instrumentation independently
selects 1% of queries before SDK sampling and exports a bounded statement
shape made from SQL keywords and placeholders. Metrics are served by
Prometheus.

### PostgreSQL development

The current local development binary defaults to SQLite. P1 deployment requires PostgreSQL (D35). Set `BONNYREAD_DB_DSN_FILE` to a file containing a
`postgres://` or `postgresql://` URL to run on PostgreSQL 15 or newer. The
equivalent environment variable is `BONNYREAD_DB_DSN`. Use one of these
settings. Bonnyread applies its catalog migrations and River migrations at
startup. Each node needs a distinct `BONNYREAD_NODE_ID` and its own state
directory. The nodes must see the same media and download paths. Use PostgreSQL
backup tooling such as `pg_dump` for recovery and `bonnyread db export` for a
logical catalog archive.

PostgreSQL deployments report a health warning until an administrator confirms
that external backups are configured, in the Backups panel or with
`PUT /api/v1/settings/backup` and `{"externalBackupAcknowledged": true}`.
Health checks also report a node clock more than 2 seconds from the database
clock and a node whose notification listener is not subscribed.

Watchers use PostgreSQL sessions for root and lease-release notifications.
Use a direct or session-pooled DSN. Each node refreshes its watcher list
every five minutes as a fallback and shares the active watchers with nodes
that have sent a heartbeat within the last 30 seconds.

On macOS, start a disposable database with Apple `container`. The script
publishes to loopback and removes the database container when stopped. The
credentials below belong to local test fixtures.

```fish
/usr/local/bin/container system start
./scripts/dev-postgres start
set -lx BONNYREAD_TEST_POSTGRES_DSN 'postgres://postgres:bonnyread_test@127.0.0.1:55432/bonnyread_test?sslmode=disable'
./scripts/check
./scripts/dev-postgres stop
```

Use `BONNYREAD_DEV_POSTGRES_PORT` to change the host port and use the matching
port in the test DSN. The Postgres tests create and remove an isolated schema
per case in the supplied database. They skip when the test DSN is unset.

Generate an ent/Atlas migration for each dialect after changing the catalog
schema. PostgreSQL generation uses the same disposable test DSN.

```fish
go generate ./internal/platform/store
go run ./internal/platform/store/migrationgen -name change_name
go run ./internal/platform/store/migrationgen -dialect postgres -name change_name
go run ./internal/platform/store/migrationgen -check
go run ./internal/platform/store/migrationgen -dialect postgres -check
```

To test a SQLite-to-PostgreSQL move, stop SQLite and use an empty PostgreSQL
database with no Bonnyread process attached. Prepare its schema with
`bonnyread migrate up` and the PostgreSQL DSN configured. Then run the copy.

```fish
set -lx BONNYREAD_DB_DSN_FILE /path/to/postgres-dsn-file
bonnyread migrate up
read -l target_dsn < "$BONNYREAD_DB_DSN_FILE"
bonnyread db copy --from sqlite:/path/to/bonnyread.sqlite3 --to "$target_dsn"
```

The command verifies and reports row counts for the catalog and River's job
and queue tables. It refuses an in-use SQLite source or a target with
installation data. For an older SQLite schema it upgrades a temporary copy
before transferring rows.

### Transmission qualification

The adapter and lifecycle tests passed against an isolated Transmission 4.0.6
daemon (RPC v17) on a host-only network. The adapter test checked that a torrent
could be found by label and save path after add. The lifecycle test followed a
private torrent through import, seeding and removal. A separate synthetic test,
`TestTransmissionRestartAfterLostAddResponse`, drops the add reply, restarts
Bonnyread and verifies that import completes with exactly one add.

`TestTransmissionDaemonAdapter` and `TestTransmissionDaemonLifecycle` run against
a real, disposable Transmission 4.0.x daemon and are skipped otherwise. Run the
daemon on a host-only network with RPC authentication on and with DHT, PEX, LPD
and port forwarding off. The tests make private torrents with random data and no
tracker, and serve the data from a web seed in the test process, so no peer is
involved.

```fish
set -x BONNYREAD_TEST_TRANSMISSION_URL http://127.0.0.1:59091
set -x BONNYREAD_TEST_TRANSMISSION_USER synthetic-user
set -x BONNYREAD_TEST_TRANSMISSION_SECRET synthetic-password
set -x BONNYREAD_TEST_TRANSMISSION_DIR /path/with/the/same/name/in/the/daemon
set -x BONNYREAD_TEST_TRANSMISSION_SEED_HOST 192.168.128.1 # This host, as the daemon sees it.
go test -race -run TransmissionDaemon -v ./internal/app
```

### Browser tests

`./scripts/check-web-e2e` runs the Playwright suite in `web/e2e/`. It builds
the SPA and the real `bonnyread` and `fixture` binaries, then starts one
disposable deployment per test on random loopback ports: fresh state, download,
library and read-only adoption roots, the Go fixture providers, and in-process
fakes for NZBFast and the Radarr/Sonarr preview origins. Tests cover Owner
sign-in, the dashboard, monitor/search/grab/import over SSE, a SIGKILL restart
mid-download, library adoption and the settings preview with secret checks,
plus axe accessibility checks. The suite makes no external requests.

```fish
./scripts/check-web-e2e                              # install, build, run all
./scripts/check-web-e2e e2e/acquisition.spec.ts      # extra args go to playwright test
```

Set `BONNYREAD_E2E_SKIP_INSTALL=1` to skip `npm ci`, `CHROMIUM_EXECUTABLE` to
use an installed Chromium instead of downloading one, and `BONNYREAD_E2E_KEEP=1`
to keep a failed test's temporary deployment. CI uploads traces only when the
`web-e2e` job fails.

### Restore

Restore is staged (PLT-112) and works offline, with the same state directory
configured:

1. Stop the service.
2. Run `bonnyread backup restore --archive /absolute/path/to/bonnyread-<version>-<timestamp>.tar.zst`.
   This command validates the archive and extracts it to `state/restore-pending/`.
   It checks the manifest, the SQLite dialect, that this binary knows the schema
   version, the archive members and sizes, `PRAGMA integrity_check` and
   `foreign_key_check`. It refuses to run while the service holds the state
   directory, and it leaves the live database untouched.
3. Start the service. Before it opens the database, it swaps the staged file
   in and keeps the replaced database (with any `-wal`/`-shm` files) as
   `state/pre-restore-<timestamp>.db`. Migrations then run as usual,
   including the pre-migration snapshot when the restored schema is older.

An interrupted swap resumes on the next start. To cancel a staged restore
before starting, remove `state/restore-pending/`.

To restore an encrypted `.tar.zst.age` archive, set
`BONNYREAD_BACKUP_PASSPHRASE_FILE` for the restore command.

## Existing libraries and settings previews

Sign in as the Owner and use **Library adoption** to scan the configured
movie roots. Review the title, release year, slot, and extras before
confirming a placement. Kodi NFO, Plex Match, and MP4-family `mdta` movie IDs
take precedence over filename hints. The configured fixture catalog can resolve
its seeded external ID; other movies can use their parsed metadata and operator
confirmation. The catalog records the existing folder and registers subtitles,
NFO files, and artwork. Use filesystem mounts with read-only
permissions for media whose access timestamps must also be preserved.

**Settings preview** fetches settings from the configured Radarr or Sonarr
origin. It supports the exact versions in the
[preview fixtures](testdata/settings-preview/README.md). Results show the
upstream source field and mapping status. Connection credentials that would
be needed for a later setup require re-entry.

| Variable | Role |
| --- | --- |
| `BONNYREAD_ADOPTION_ROOTS` | Absolute movie roots separated by the OS path-list separator (`:` on macOS and Linux). Configure disjoint roots outside the writable download, library, and state trees. |
| `BONNYREAD_TV_LIBRARY_DIR` | Optional existing writable directory for TV monitoring. Keep it separate from movie, adoption, download, and state roots. Bonnyread binds this directory to the TV catalog on first setup. |
| `BONNYREAD_RADARR_PREVIEW_ORIGIN` | Optional Radarr HTTP(S) origin with no base path, credentials, or query |
| `BONNYREAD_RADARR_PREVIEW_KEY_FILE` | File containing the Radarr preview API key |
| `BONNYREAD_SONARR_PREVIEW_ORIGIN` | Optional Sonarr HTTP(S) origin with no base path, credentials, or query |
| `BONNYREAD_SONARR_PREVIEW_KEY_FILE` | File containing the Sonarr preview API key |

The [existing library fixture](testdata/library-adoption/README.md) provides
a disposable movie folder for local verification.
