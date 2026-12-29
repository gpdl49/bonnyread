# Bonnyread desktop app

The Tauri 2 desktop app (11-api-and-clients.md API-080..API-085, roadmap
E1.8). It has two crates:

- `core/` (`bonnyread-desktop-core`) holds all native logic with no UI
  toolkit, so it builds and tests headlessly on every desktop OS:
  - `service`: detects, installs and starts the local core through
    `bonnyread service status|install|start` (DEP-030..DEP-037), with an OS
    elevation prompt (`pkexec`, the macOS administrator prompt or UAC), or
    `sudo -n` for headless runs. `LocalTarget` gives the endpoint and the
    service account: `<data>/state/run/bonnyread.sock` with `bonnyread`
    (Linux) or `_bonnyread` (macOS LaunchDaemon), and
    `\\.\pipe\bonnyread` with `NT SERVICE\bonnyread` (Windows).
  - `firstrun`: E1.8. Ensure the service, pair over the local endpoint with
    `desktop/local-pairing`, create the Owner (API-096), save the
    credential and then the profile. A linked OS account pairs again
    without a password (API-097).
  - `profiles`: server profiles `{serverId, name, urls, certFingerprint?,
    credentialRef, lastSeen}` in `profiles.json` in the app config directory.
    The file holds no secret. Writes are atomic, and the file is mode 0600
    on Unix.
  - `credentials`: device credentials in the OS keychain (API-081): service
    `dev.bonnyread.desktop`, account the server ID. Headless runs can use a
    memory store instead.
  - `transport`: the native transport. It tries a profile's URLs in order
    with 2 s timeouts and checks `/meta.serverId` before reading the
    credential (API-090). It also checks API versions (API-084), pins the
    SHA-256 of the server's SPKI when the profile has a fingerprint
    (API-082), never follows redirects, forwards only `/api/v1/` paths and
    drops caller-supplied credentials. Remote profiles are added by URL and
    pairing code (`POST /api/v1/pairing/claim`, API-099, flow F3).
  - `events`: server-sent events over the native transport (API-060..067).
    An incremental `text/event-stream` parser feeds a reconnect loop. The
    loop sends `Last-Event-ID`, so the server replays or sends `reset`
    (API-065). It honours `retry:` and backs off up to 30 s.
  - `notify`: which events become OS notifications (API-083): request
    approvals and declines, newly paired devices, and changes in failing
    health checks.
  - `signin`: native sign-in to a server by URL, or to the local server
    for an OS account not linked to a user (API-102, flow F4). It does a
    password sign-in with `client: native` and the TOTP step, or OIDC in
    the system browser with a loopback redirect on `127.0.0.1` (RFC 8252
    §7.3) and PKCE (S256). The server's ID is checked again before each
    secret is sent. The device credential goes straight to the keychain.
  - `snapshot`: the offline snapshot (API-103). The web UI's last
    dashboard, queue and job views are kept per server in `snapshots/` in
    the app config directory: written at most once a minute, at most
    4 MiB, mode 0600, and deleted when the profile is forgotten.
  - `discovery` (API-089): the local endpoint first, then servers browsed
    as `_bonnyread._tcp` with `mdns-sd` (TXT `id`, `fp`, `path`), then a
    manual URL or link. LAN URLs are `https://<ip>:<port><path>`. The local
    endpoint is peer-verified (API-095), so its `local.httpUrls` and
    `certFingerprint` refresh the local profile whenever they change.
  - `lan` (DEP-003): reads and switches `/api/v1/system/lan-access` and
    reconciles the Windows firewall rule through
    `bonnyread firewall add|remove` with the service elevation (UAC).
  - `links`: parses `bonnyread://pair?s=…&u=…&fp=…&c=…` (API-099),
    `bonnyread://auth?code=…` and `bonnyread://open`.
  - `bin/firstrun.rs`: `bonnyread-desktop-firstrun`, the headless E1.8
    driver used by CI. It also checks that the event stream opens with the
    device credential.
- `src-tauri/` (`bonnyread-desktop`) is the Tauri shell. The window opens
  the bundled first-run and server screens (`ui/`): service install and
  start (API-104), the Owner form, one-time recovery codes, the server list
  with switch, forget and "Open in browser", and adding a server by URL with
  a password (and TOTP), an identity provider or a pairing code. The TOTP
  challenge, the PKCE verifier and the credential stay in Rust.
  Once connected it loads the bundled SvelteKit build. `ui/native-fetch.js`
  routes the UI's same-origin `/api/` requests to the `api_request`
  command, which adds the bearer in Rust, so the webview never sees the
  credential (API-080). The same script replaces `EventSource` with a shim
  over the `events_open` command (a Tauri channel), so the web UI's live
  updates and replay work unchanged. Navigation is limited to the bundled
  app, and no remote UI code is ever loaded (API-084).
  - Tray icon (API-083): Open, Open in browser, Start and Stop local
    service, Quit, and on Windows "Update Windows Firewall for LAN access". Closing the window keeps the app running in the tray.
  - OS notifications come from a background event stream while the app is
    connected. The same stream follows "Allow access from other devices"
    (DEP-003): on connect and on a `lan_access` change it refreshes the
    local profile and, on Windows, adds or removes the firewall rule with a
    UAC prompt, once per state (the tray item retries).
  - "Add a server" can list servers found on the LAN with their key
    fingerprints, to compare with the server's settings before pinning.
  - Offline (API-103): when a server is unreachable, "Open the last saved
    view" loads the web UI from its snapshot, read-only. The web UI shows a
    banner, refuses changes without queueing them and retries `/meta` with
    backoff capped at 30 s. `api_request` reconnects to the active profile
    as soon as the server answers.
  - `bonnyread://` deep links go through the deep-link and single-instance
    plugins. A pair link opens a confirmation screen. The link's secret stays
    in Rust and is used only after the user confirms and the server reports
    the link's server ID.

## Build

```sh
npm --prefix web ci
(cd web && BONNYREAD_WEB_BUILD_BASE= node node_modules/vite/bin/vite.js build)
node desktop/app/scripts/assemble.mjs
cargo build --manifest-path desktop/app/src-tauri/Cargo.toml
```

Linux needs the WebKitGTK 4.1 development packages. The app looks for the
core binary beside its own executable (`bonnyread` or `bonnyread.exe`).
Desktop installers must ship both together (API-085); none is built yet. The
headless packages contain only the core. Without a core binary the app
manages remote profiles only.

## E1.8 in CI

The `Desktop pairing and first run` workflow runs
`scripts/ci-first-run.sh` on Linux, macOS and Windows runners. The script
stages what the packages would provide: the core in a system location, the
service account, and on Unix the `bonnyread` group with the desktop user in
it. It then runs `bonnyread-desktop-firstrun` as that user. The driver:

1. finds the service not installed, then installs and starts it through
   `bonnyread service`;
2. waits for the endpoint and checks that a client expecting another
   service account is refused (API-095);
3. pairs, creates the Owner and saves the credential (Credential Manager on
   Windows, the login keychain on macOS, memory on Linux, whose runners have
   no Secret Service daemon) and the profile;
4. calls `GET /api/v1/auth/me` through the native transport with the stored
   credential and expects the Owner's device principal;
5. pairs again as the linked OS account (API-097) and repeats the check;
6. signs in natively with the Owner's password over the server's HTTP
   address, after a wrong password is refused (API-102), and repeats the
   check;
7. with `--check-lan` (all three OSes in CI): checks that LAN access is
   refused before the Owner has TOTP, enrols TOTP in a web session, pairs
   again (TOTP confirmation ends device credentials), turns LAN access on,
   checks the local endpoint's URLs and pin and the refreshed profile, a
   pinned HTTPS request on loopback and on each LAN address, that a wrong
   pin and a foreign `Host` are refused, the mDNS advertisement (a warning
   only, as runner networks may drop multicast), the Windows firewall rule
   through the helper, and turning it off again;
8. uninstalls the service.

The same job builds the Tauri shell on all three OSes. The window itself is
not driven in CI.

## Not done yet

- Code signing and notarisation (Windows Authenticode, Apple Developer ID)
  are deferred to the first public release (D32) and need developer accounts.
  Bundling is off (`bundle.active: false`), so there are no desktop installers.
- D31 has the desktop installers bundle `ffprobe`. Until then the core needs one
  on its `PATH`, and imports wait without it.
- Enrolling TOTP needs a web session (`x-session-only`), so an Owner who
  uses only the desktop app enrols in a browser at the loopback URL before
  turning on LAN access; confirming TOTP ends the Owner's device
  credentials, and the app pairs again over the local endpoint.
- The OIDC browser sign-in is unit-tested (PKCE, the loopback callback),
  but CI has no identity provider, so it doesn't run it end to end.
- The macOS default LaunchAgent has no local endpoint (OPN-023), so the app
  installs the system LaunchDaemon. DEP-031's start and stop rights for the
  installing user are not granted yet, so start and stop prompt for
  elevation.
