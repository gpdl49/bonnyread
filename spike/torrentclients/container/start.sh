#!/bin/sh
set -eu
mkdir -p /downloads /fixture
export HOME=/fixture
case "$1" in
  qbit4|qbit5)
    mkdir -p /fixture/qBittorrent/config
    cp /harness/qBittorrent.conf /fixture/qBittorrent/config/
    exec /app/qbittorrent-nox --profile=/fixture --webui-port="$2"
    ;;
  transmission)
    cp /harness/transmission.json /fixture/settings.json
    exec transmission-daemon -f -g /fixture -p "$2"
    ;;
  deluge)
    # localclient lets the Web UI attach to the local daemon.
    printf '%s\n' 'localclient:t06-local-client:10' 'synthetic-user:synthetic-password:10' > /fixture/auth
    # Deluge's Config format stores a version object followed by settings.
    printf '%s\n' '{"file":1,"format":1}' '{"download_location":"/downloads","dht":false,"lsd":false,"utpex":false,"upnp":false,"natpmp":false}' > /fixture/core.conf
    /lsiopy/bin/deluged -d -c /fixture &
    exec /lsiopy/bin/deluge-web -d -c /fixture -i 127.0.0.1 -p "$2" --no-ssl
    ;;
  rtorrent)
    mkdir -p /fixture/session
    nginx -c /harness/nginx.conf
    exec rtorrent -n -o import=/harness/rtorrent.rc
    ;;
esac
