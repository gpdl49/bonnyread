#!/bin/sh
# Supervise the real daemon and apply the exit only after it has a netmap.
set -eu

socket=/var/run/tailscale/tailscaled.sock
status_file=/tmp/bonnyread-vpn-status
ts() {
    timeout 25 tailscale --socket="$socket" "$@"
}

status() {
    printf '%s\n' "$*" > "$status_file"
    printf 'Torrent VPN: %s\n' "$*" >&2
}

# While saved preferences are being replaced, block non-root routes after
# the cluster Web API rules and before Tailscale's rules. nftables continues
# to enforce the ordinary-interface kill switch after this gate is opened.
families=-4
if grep -q . /proc/net/if_inet6 2>/dev/null; then
    families="-4 -6"
fi
startup_gate() {
    for family in $families; do
        ip "$family" rule "$1" pref 101 uidrange 1-4294967294 blackhole
    done
}
for family in $families; do
    ip "$family" rule del pref 101 uidrange 1-4294967294 blackhole 2>/dev/null || true
    ip "$family" rule add pref 101 uidrange 1-4294967294 blackhole
done

status "starting tailscaled"
mkdir -p "${socket%/*}"
tailscaled --socket="$socket" --statedir=/var/lib/tailscale --tun=tailscale0 &
daemon=$!

configure() {
    # 'set' has no advertise-tags flag in the pinned client. 'up' applies
    # tags and the other managed preferences, without an exit name during login.
    set -- --reset --timeout=20s --accept-dns=false --accept-routes=false \
        --advertise-routes= --ssh=false --netfilter-mode=off \
        --hostname="$BONNYREAD_TS_HOSTNAME" --advertise-tags="$BONNYREAD_TS_TAGS" \
        --login-server="${BONNYREAD_TS_LOGIN_SERVER:-https://controlplane.tailscale.com}"
    while :; do
        state=$(ts status --json --peers=false 2>/dev/null |
            sed -n 's/.*"BackendState": "\([^"]*\)".*/\1/p')
        case "$state" in
            Running|Stopped)
                if ts up "$@" >/dev/null 2>&1; then break; fi
                status "could not apply Tailscale preferences; retrying"
                ;;
            NeedsLogin)
                # Suppress CLI output on this path so a credential or login URL
                # cannot be echoed. The daemon still reports its own diagnostics.
                if ts up "$@" --auth-key="$TS_AUTHKEY" >/dev/null 2>&1; then break; fi
                status "Tailscale login failed or timed out; check auth Secret and device approval"
                ;;
            NeedsMachineAuth)
                status "waiting for Tailscale device approval"
                ;;
        esac
        sleep 3
    done

    until ts set --exit-node="$BONNYREAD_TS_EXIT_NODE" --exit-node-allow-lan-access=false; do
        status "could not select exit node $BONNYREAD_TS_EXIT_NODE; retrying"
        sleep 3
    done
    startup_gate del
    status "selected exit node $BONNYREAD_TS_EXIT_NODE"
}

configure &
configuration=$!
stopping=false
# shellcheck disable=SC2329
stop() {
    stopping=true
    kill -TERM "$configuration" "$daemon" 2>/dev/null || true
}
trap stop TERM INT
code=0
wait "$daemon" || code=$?
if [ "$stopping" = true ]; then
    # A trapped signal interrupts wait before the daemon has shut down.
    code=0
    wait "$daemon" || code=$?
fi
kill -TERM "$configuration" 2>/dev/null || true
wait "$configuration" 2>/dev/null || true
exit "$code"
