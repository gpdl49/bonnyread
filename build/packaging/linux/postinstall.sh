#!/bin/sh
# Post-install of the headless deb and rpm (13-deployment.md DEP-031, DEP-035).
set -eu

data=/var/lib/bonnyread
unit=/etc/systemd/system/bonnyread.service
bin=/usr/bin/bonnyread

# deb passes "configure [old-version]"; rpm passes 1 (install) or 2 (upgrade).
case "${1:-configure}" in
configure | 1 | 2) ;;
*) exit 0 ;;
esac

if ! getent group bonnyread >/dev/null; then
	groupadd --system bonnyread
fi
if ! getent passwd bonnyread >/dev/null; then
	useradd --system --gid bonnyread --home-dir "$data" --no-create-home --shell /usr/sbin/nologin bonnyread
fi
mkdir -p "$data"
chown bonnyread:bonnyread "$data"
chmod 0750 "$data"

# A first installation grants the installing user the bonnyread group and local
# pairing. An upgrade keeps what the unit already grants.
installing_user=
if [ ! -e "$unit" ]; then
	candidate=${SUDO_USER:-}
	if [ -z "$candidate" ] && [ -n "${PKEXEC_UID:-}" ]; then
		candidate=$(getent passwd "$PKEXEC_UID" | cut -d: -f1)
	fi
	if [ -n "$candidate" ] && [ "$candidate" != root ]; then
		case $candidate in
		*[!A-Za-z0-9_.-]*)
			echo "bonnyread: not granting pairing to user \"$candidate\": unsupported characters in the name" >&2
			;;
		*)
			if usermod -a -G bonnyread "$candidate"; then
				installing_user=$candidate
			else
				echo "bonnyread: could not add $candidate to the bonnyread group" >&2
			fi
			;;
		esac
	fi
fi

if [ ! -d /run/systemd/system ]; then
	echo "bonnyread: systemd is not running, so no service was registered."
	echo "bonnyread: on a systemd host, run: bonnyread service install --data $data --user bonnyread --env BONNYREAD_SETUP_URL_LOG=true"
	exit 0
fi

if [ ! -e "$unit" ]; then
	set -- --data "$data" --user bonnyread --env BONNYREAD_SETUP_URL_LOG=true
	if [ -n "$installing_user" ]; then
		set -- "$@" --grant-pairing "$installing_user"
	fi
	"$bin" service install "$@"
	"$bin" service start || echo "bonnyread: the service did not start; see: journalctl -u bonnyread" >&2
	exit 0
fi

# Upgrade. `service install` refuses to overwrite a unit, so reinstall it with
# the options the current one records. Drop-ins (systemctl edit) are untouched.
enabled=$(systemctl is-enabled bonnyread 2>/dev/null || true)
case $enabled in
masked*) exit 0 ;;
esac
active=$(systemctl is-active bonnyread 2>/dev/null || true)

set --
while IFS= read -r line; do
	case $line in
	User=*) set -- "$@" --user "${line#User=}" ;;
	Environment=BONNYREAD_DATA_DIR=*) set -- "$@" --data "${line#Environment=BONNYREAD_DATA_DIR=}" ;;
	Environment=BONNYREAD_LOCAL_PAIRING_PRINCIPALS=*) set -- "$@" --grant-pairing "${line#Environment=BONNYREAD_LOCAL_PAIRING_PRINCIPALS=}" ;;
	# Set by `service install` itself.
	Environment=BONNYREAD_STATE_DIR=* | Environment=BONNYREAD_LOCAL_ENDPOINT=*) ;;
	Environment=*) set -- "$@" --env "${line#Environment=}" ;;
	esac
done <"$unit"

previous=$(mktemp)
cp -p "$unit" "$previous"
"$bin" service stop || true
"$bin" service uninstall
if ! "$bin" service install "$@"; then
	# Put the previous definition back rather than leave no service.
	cp -p "$previous" "$unit"
	rm -f "$previous"
	systemctl daemon-reload
	echo "bonnyread: could not reinstall the service; the previous unit is restored" >&2
	exit 1
fi
rm -f "$previous"
if [ "$enabled" = disabled ]; then
	systemctl disable bonnyread
fi
# A service the administrator stopped stays stopped.
if [ "$active" != inactive ]; then
	"$bin" service start || echo "bonnyread: the service did not start; see: journalctl -u bonnyread" >&2
fi
