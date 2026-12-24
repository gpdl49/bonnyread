# Desktop local pairing

This Rust crate implements the native part of E1.8 for Linux and macOS. It
speaks the existing HTTP/1.1 protocol over the Unix socket (API-091 and
API-095–097).

A Tauri shell should construct `LocalPairing` in Rust using the absolute
socket pathname and the expected service UID from trusted installation
configuration. Resolve the service account independently of the socket or
its containing directory. For an existing profile, pass its pinned server
ID. For a new profile, the client learns the ID from `/api/v1/meta` only
after kernel peer verification.

1. Call `begin` with the device name. The result is an Owner form, a native
   sign-in prompt, or a paired device.
2. Keep `PendingOwner` in Rust state while the form is open. Call
   `PendingOwner::complete` with the username, password and optional TOTP
   enrollment. Completion checks the kernel peer and the original server ID
   on the connection that will carry the credentials. A failed completion
   requires a fresh `begin`.
3. Keep `PairedDevice` in Rust and call `save_credential` on a blocking
   thread. It writes to Linux Secret Service or macOS Keychain under
   service `dev.bonnyread.desktop` and account `serverId`. Retain the
   object on keychain failure so saving can be retried. Publish the
   profile to the UI once the write succeeds, with the keychain reference
   only. Take any TOTP recovery codes for a one-time display.

The native shell still needs to wire this crate to the first-run UI and
trusted service settings. Service installation, Windows pipes, profile
persistence and the post-pairing API transport are separate work. The
advertised URLs are profile metadata. The pairing code never connects
to them and never follows redirects.

Run `cargo test --locked --manifest-path desktop/local-pairing/Cargo.toml`
from the repository root for the tests with synthetic Unix peers.

The Desktop Unix pairing workflow also runs the Rust client against a
temporary Go server on Linux and macOS. The fixture uses Bonnyread's
Unix listener, pairing handlers, SQLite backend and authenticated HTTP API.
It uses the current account and group, an ephemeral loopback port and fresh
state. The test covers wrong service UID, wrong saved server ID, a replacement
server while the Owner form is open, first-Owner creation and an authenticated
`GET /api/v1/auth/me` with the issued device bearer. The test keeps the bearer
in memory and needs no installed service or keychain.

To run that test locally, build `./desktop/local-pairing/testdata/pairing-server`
with `go build -mod=readonly -o` targeting a binary in a temporary directory.
Set `BONNYREAD_PAIRING_FIXTURE` to the absolute path of that binary. Use a short
`TMPDIR` with secure ancestors for the Unix socket, such as a root-owned,
sticky `/tmp` with mode 1777, then run:

```sh
cargo test --locked --manifest-path desktop/local-pairing/Cargo.toml \
  --lib go_interop::first_run_against_go_server -- --ignored --exact
```
