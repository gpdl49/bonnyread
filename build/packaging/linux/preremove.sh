#!/bin/sh
# Pre-remove of the headless deb and rpm (13-deployment.md DEP-035). The data
# directory and the bonnyread user are kept (DEP-030).
set -eu

# deb passes remove, deconfigure or upgrade; rpm passes 0 (erase) or 1 (upgrade).
case "${1:-remove}" in
remove | deconfigure | 0) ;;
*) exit 0 ;;
esac

[ -e /etc/systemd/system/bonnyread.service ] || exit 0
if [ ! -d /run/systemd/system ]; then
	echo "bonnyread: systemd is not running; remove /etc/systemd/system/bonnyread.service by hand" >&2
	exit 0
fi
/usr/bin/bonnyread service stop || true
/usr/bin/bonnyread service uninstall || echo "bonnyread: could not uninstall the service" >&2
