#!/usr/bin/env bash
# E1.8 headless first run on a disposable CI runner (Linux, macOS, Windows).
#
# Stages what the OS packages would provide (the core binary in a system
# location, the service account and the bonnyread group), then runs
# bonnyread-desktop-firstrun as the unprivileged desktop user. The driver
# detects the missing service, installs and starts it through
# `bonnyread service`, pairs over the local socket or named pipe, creates the
# Owner, stores the device credential and calls the API with it. The service
# is uninstalled at the end.
#
# usage: ci-first-run.sh CORE_BINARY DRIVER_BINARY
# This script changes system state (accounts, services). Run it only on a
# throwaway machine.
set -euo pipefail

core=$1
driver=$2
config=$(mktemp -d)
export BR_FIRST_RUN_PASSWORD="first-run-${RANDOM}-paper-lantern-235"

core_env() {
	local data=$1 sep=$2
	printf '%s\n' \
		"--env" "BONNYREAD_INDEXER_URL=http://127.0.0.1:9" \
		"--env" "BONNYREAD_INDEXER_KEY_FILE=${data}${sep}secrets${sep}indexer" \
		"--env" "BONNYREAD_NZBFAST_URL=http://127.0.0.1:9" \
		"--env" "BONNYREAD_NZBFAST_KEY_FILE=${data}${sep}secrets${sep}nzbfast" \
		"--env" "BONNYREAD_DOWNLOAD_DIR=${data}${sep}downloads"
	# No BONNYREAD_LIBRARY_DIR: a fresh install adds its library in first run
	# (11-api F1), and Windows cannot verify root separation for a configured
	# library yet (libraryadoption.ErrUnsupported).
}

stage_data() {
	# Synthetic adapter credentials; install hands the tree to the service.
	local data=$1
	sudo mkdir -p "$data/secrets" "$data/downloads"
	echo synthetic-indexer-key | sudo tee "$data/secrets/indexer" >/dev/null
	echo synthetic-downloader-key | sudo tee "$data/secrets/nzbfast" >/dev/null
}

case "$(uname -s)" in
Linux)
	data=/var/lib/bonnyread
	sudo useradd --system --user-group --no-create-home --shell /usr/sbin/nologin bonnyread
	# Package scripts add the desktop user to the group (DEP-031).
	sudo usermod -aG bonnyread "$USER"
	sudo install -D -m 0755 "$core" /usr/local/libexec/bonnyread-desktop/bonnyread
	stage_data "$data"
	mapfile -t envs < <(core_env "$data" /)
	# sudo -u re-reads the group list, as a new login would. Linux CI has
	# no Secret Service daemon, so the credential stays in memory there.
	sudo -u "$USER" --preserve-env=BR_FIRST_RUN_PASSWORD,PATH "$driver" \
		--core /usr/local/libexec/bonnyread-desktop/bonnyread --elevation sudo \
		--config-dir "$config" --credentials memory \
		--username desktop-owner --password-env BR_FIRST_RUN_PASSWORD \
		--grant-pairing "$USER" "${envs[@]}" --uninstall
	;;
Darwin)
	data="/Library/Application Support/bonnyread"
	sudo dscl . -create /Groups/bonnyread PrimaryGroupID 391
	sudo dscl . -create /Groups/bonnyread RealName "Bonnyread"
	sudo dscl . -create /Users/_bonnyread
	sudo dscl . -create /Users/_bonnyread UniqueID 391
	sudo dscl . -create /Users/_bonnyread PrimaryGroupID 391
	sudo dscl . -create /Users/_bonnyread UserShell /usr/bin/false
	sudo dscl . -create /Users/_bonnyread NFSHomeDirectory /var/empty
	sudo dseditgroup -o edit -a "$USER" -t user bonnyread
	# launchd spawns the core as _bonnyread, which needs search rights on
	# every directory above it; runner images may tighten /usr/local.
	sudo install -d -m 0755 /usr/local/libexec/bonnyread-desktop
	sudo chmod a+rx /usr/local /usr/local/libexec
	sudo install -m 0755 "$core" /usr/local/libexec/bonnyread-desktop/bonnyread
	ls -ld / /usr /usr/local /usr/local/libexec /usr/local/libexec/bonnyread-desktop /usr/local/libexec/bonnyread-desktop/bonnyread
	# Fail here, with the reason, if the service account cannot run it.
	sudo -u _bonnyread test -x /usr/local/libexec/bonnyread-desktop/bonnyread
	stage_data "$data"
	envs=()
	while IFS= read -r line; do envs+=("$line"); done < <(core_env "$data" /)
	# The default LaunchAgent has no local endpoint yet (OPN-023), so the
	# desktop installs the LaunchDaemon. The credential goes to the login
	# keychain.
	sudo -u "$USER" --preserve-env=BR_FIRST_RUN_PASSWORD,PATH "$driver" \
		--core /usr/local/libexec/bonnyread-desktop/bonnyread --elevation sudo \
		--config-dir "$config" --credentials keychain \
		--username desktop-owner --password-env BR_FIRST_RUN_PASSWORD \
		"${envs[@]}" --uninstall
	;;
MINGW* | MSYS* | CYGWIN*)
	# The runner account is an elevated Administrator, as an installer is.
	data='C:\ProgramData\bonnyread'
	install_dir="$(cygpath -u "$PROGRAMFILES")/bonnyread-desktop"
	mkdir -p "$install_dir" "$(cygpath -u "$data")/secrets" "$(cygpath -u "$data")/downloads"
	cp "$core" "$install_dir/bonnyread.exe"
	echo synthetic-indexer-key >"$(cygpath -u "$data")/secrets/indexer"
	echo synthetic-downloader-key >"$(cygpath -u "$data")/secrets/nzbfast"
	envs=()
	while IFS= read -r line; do envs+=("$line"); done < <(core_env "$data" '\')
	"$driver" --core "$(cygpath -w "$install_dir/bonnyread.exe")" --elevation none \
		--config-dir "$(cygpath -w "$config")" --credentials keychain \
		--username desktop-owner --password-env BR_FIRST_RUN_PASSWORD \
		--grant-pairing "$(whoami)" "${envs[@]}" --uninstall
	;;
*)
	echo "unsupported OS $(uname -s)" >&2
	exit 1
	;;
esac
