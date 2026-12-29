#!/bin/sh
set -eu
cd "$(dirname "$0")"

# A full Docker engine is needed for network namespaces and docker exec.
arch=$(docker info --format '{{.Architecture}}')
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) echo "Unsupported Docker architecture: $arch" >&2; exit 2 ;;
esac

scratch=$(mktemp -d)
cleanup() {
  rm -rf "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$scratch/d40" .
chmod 755 "$scratch/d40"

run() {
  label=$1 client=$2 port=$3 image=$4
  echo "=== $label ($image) ==="
  (
    container_id=$(docker run -d --network none --entrypoint /bin/sh \
      --mount "type=bind,src=$PWD/container,dst=/harness,readonly" \
      --mount "type=bind,src=$scratch/d40,dst=/d40,readonly" \
      "$image" /harness/start.sh "$label" "$port") || exit
    trap cleanup_container EXIT
    cleanup_container() { docker rm -f "$container_id" >/dev/null; }
    docker exec -e D40_TARGET="$label" -e D40_CLIENT="$client" -e D40_PORT="$port" \
      "$container_id" /d40 -test.run '^TestLive$' -test.v -test.timeout 4m
  )
}

status=0
for label in "${@:-all}"; do
  case "$label" in
    all) set -- qbit4 qbit5 transmission deluge rtorrent; break ;;
    qbit4|qbit5|transmission|deluge|rtorrent) ;;
    *) echo "Unknown daemon: $label" >&2; exit 2 ;;
  esac
done
for label in "$@"; do
  case "$label" in
    qbit4) run "$label" qbittorrent 8080 docker.io/linuxserver/qbittorrent@sha256:d0e89cc6b164dc3df15020d811fbab482f2fae98bd386a581b0d12a3b83e1898 || status=1 ;;
    qbit5) run "$label" qbittorrent 8080 docker.io/linuxserver/qbittorrent@sha256:1ea873647c43d566f251a7122aee330b184509c57ee3257ed19f62dac0f8f24b || status=1 ;;
    transmission) run "$label" transmission 9091 docker.io/linuxserver/transmission@sha256:452310cb020c036d293e879698097acb6cc653db2676610bf8e3b58a3f4d2af5 || status=1 ;;
    deluge) run "$label" deluge 8112 docker.io/linuxserver/deluge@sha256:87820bb69210807122163626c591a5a832ab6dc3654df21d26256e7cc01ceaf7 || status=1 ;;
    rtorrent) run "$label" rtorrent 8080 docker.io/crazymax/rtorrent-rutorrent@sha256:d919aa33e08b95b87670502f174dfee4d83050cd70a9a9597ef94e9ebfdac6de || status=1 ;;
  esac
done
exit "$status"
