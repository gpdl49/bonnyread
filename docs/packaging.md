# Headless packages

Native packages and service installers are deferred beyond P1 (D35). The commands below build the existing development artifacts. The container already bundles `ffprobe`; packages will bundle it when package work resumes.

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
the licence texts in every package. `ffprobe` and `fpcalc` are not
bundled, although D31 and ARC-055 call for `ffprobe` in the desktop installers.
Install `ffprobe` and make it available on the service's `PATH`: without it,
imports wait and health reports the missing tool.

## Linux

The package creates the `bonnyread` user and group and `/var/lib/bonnyread`,
then runs `bonnyread service install` and starts the service. On first
installation the user behind `sudo` or `pkexec` joins the group and may pair
over the local endpoint. Without a running systemd it registers no service and
prints the command to run.

The core starts without indexer, NZBFast or library settings and reports them
as health warnings until first run adds them. To set environment variables, use
`sudo systemctl edit bonnyread`. Logs are in `journalctl -u bonnyread`.

An upgrade reinstalls the unit with the data directory, account, pairing users
and `--env` settings the old unit records. Other edits to the unit file itself
are lost, so put changes in drop-ins (`systemctl edit`). Removal uninstalls the
service and keeps `/var/lib/bonnyread` and the account.

## Windows

`bonnyread-setup-<version>-amd64.exe` installs to
`%ProgramFiles%\bonnyread`; `/S` installs silently. It runs
`bonnyread service install --data "%ProgramData%\bonnyread" --grant-pairing current-user --env BONNYREAD_SETUP_URL_LOG=true`
and starts the service. `service install` gives the data directory a
protected ACL (SYSTEM and Administrators full control, `NT SERVICE\bonnyread`
modify) and resets everything below it to inherit only. `current-user` is
the installing user's SID, so the desktop app can create the Owner over the
named pipe (DEP-031). A silent install running as SYSTEM grants nobody; set up
the Owner with `bonnyread setup-url`. If a standard user elevates with another
administrator's credentials, that administrator's SID is granted. Running a newer
installer registers the service again, which drops settings added to it by
hand. Uninstalling keeps the data directory.

The core starts without indexer, NZBFast or library settings and reports them
as health warnings until first run adds them.
