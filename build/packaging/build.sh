#!/bin/sh
# Builds the headless packages (13-deployment.md DEP-035, DEP-038): deb and rpm
# for amd64 and arm64, and the Windows NSIS installer.
#
# Usage: build/packaging/build.sh VERSION OUT_DIR
#
# VERSION is a semantic version such as 0.1.0 or 0.0.0-ci.7. Build the web UI
# first (npm ci && npm run build in web/). NFPM and MAKENSIS override the
# commands; MAKENSIS= (empty) skips the Windows installer.
set -eu

version=${1:?usage: build.sh VERSION OUT_DIR}
out=${2:?usage: build.sh VERSION OUT_DIR}
nfpm=${NFPM:-nfpm}
makensis=${MAKENSIS-makensis}
root=$(CDPATH='' cd -- "$(dirname -- "$0")/../.." && pwd)

[ -f "$root/web/build/index.html" ] || {
	echo "build.sh: web/build is missing; run npm ci && npm run build in web/" >&2
	exit 1
}
mkdir -p "$out"
out=$(CDPATH='' cd -- "$out" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$root"

# go-licenses is built for this host, then run once per target OS (D5, RDM-024).
GOBIN="$work/bin" GOOS='' GOARCH='' go install github.com/google/go-licenses/v2@v2.0.1
ldflags=$(./scripts/build-ldflags)

build() { # GOOS GOARCH OUTPUT
	CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -tags webui -ldflags "$ldflags" -o "$3" ./cmd/bonnyread
}
licenses() { # GOOS GOARCH DIR
	CGO_ENABLED=0 GOOS=$1 GOARCH=$2 GO_LICENSES="$work/bin/go-licenses" ./scripts/check-licenses "$3"
}

for arch in amd64 arm64; do
	stage=$work/linux-$arch
	mkdir -p "$stage"
	build linux "$arch" "$stage/bonnyread"
	licenses linux "$arch" "$stage/licenses"
	cp LICENSE build/packaging/nfpm.yaml build/packaging/linux/postinstall.sh build/packaging/linux/preremove.sh "$stage/"
	for format in deb rpm; do
		(cd "$stage" && ARCH=$arch VERSION=$version $nfpm package --config nfpm.yaml --packager "$format" --target "$out/")
	done
done

if [ -n "$makensis" ]; then
	stage=$work/windows-amd64
	mkdir -p "$stage"
	build windows amd64 "$stage/bonnyread.exe"
	licenses windows amd64 "$stage/licenses"
	$makensis -V3 -WX -DVERSION="$version" -DBINARY="$stage/bonnyread.exe" -DLICENSE="$root/LICENSE" \
		-DLICENSES="$stage/licenses" -DOUTFILE="$out/bonnyread-setup-$version-amd64.exe" \
		build/packaging/windows/bonnyread.nsi
fi
