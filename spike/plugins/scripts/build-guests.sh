#!/bin/sh
# Builds both spike guests with the standard Go toolchain (GOOS=wasip1,
# reactor via -buildmode=c-shared) into testdata/wasm/. TinyGo and Rust are
# not used; see VERSIONS.md.
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
out=$root/testdata/wasm
mkdir -p "$out"
cd "$root/guest"
for g in bonny extism; do
    GOOS=wasip1 GOARCH=wasm go build -trimpath -buildmode=c-shared -o "$out/$g.wasm" "./$g"
    GOOS=wasip1 GOARCH=wasm go build -trimpath -buildmode=c-shared -ldflags='-s -w' -o "$out/$g.stripped.wasm" "./$g"
done
ls -l "$out"/*.wasm
