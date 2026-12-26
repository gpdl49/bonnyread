# Headless packages

`build/packaging/` builds the headless Linux packages and Windows installer
(13-deployment.md DEP-033, DEP-035, DEP-038). The `Packages` workflow builds
them on every relevant change and keeps them as run artifacts. They are not
signed or published.

## Build locally

Needs Go, Node 24, [nfpm](https://nfpm.goreleaser.com/) 2.49.2 and, for the
Windows installer, NSIS (`makensis`). All of it builds on Linux.

```sh
npm --prefix web ci
npm --prefix web run build
build/packaging/build.sh 0.0.0-dev ./dist
```

Set `NFPM` or `MAKENSIS` to use another command; `MAKENSIS=` skips the Windows
installer. The script runs `scripts/check-licenses` and ships its report and
the licence texts in every package. `ffprobe` and `fpcalc` are not bundled.

## Linux

The package creates the `bonnyread` user and group and `/var/lib/bonnyread`,
then runs `bonnyread service install` and starts the service. On first
installation the user behind `sudo` or `pkexec` joins the group and may pair
over the local endpoint. Without a running systemd it registers no service and
prints the command to run.

The core does not yet start without its indexer and NZBFast settings. Add them
as environment variables with `sudo systemctl edit bonnyread`; see
`journalctl -u bonnyread` for the one that is missing.

An upgrade reinstalls the unit with the data directory, account, pairing users
and `--env` settings the old unit records. Other edits to the unit file itself
are lost, so put changes in drop-ins (`systemctl edit`). Removal uninstalls the
service and keeps `/var/lib/bonnyread` and the account.

## Windows

`bonnyread-setup-<version>-amd64.exe` installs to
`%ProgramFiles%\bonnyread`; `/S` installs silently. It restricts
`%ProgramData%\bonnyread` to SYSTEM, Administrators and the service account,
installs the service with `SETUP_URL_LOG=true` and starts it. Running a newer
installer registers the service again, which drops settings added to it by
hand. Uninstalling keeps the data directory.

The installer does not set `--grant-pairing` yet, and as on Linux the core
needs its indexer and NZBFast settings before it stays running.
