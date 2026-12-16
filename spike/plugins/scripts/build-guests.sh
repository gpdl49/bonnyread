#!/bin/sh
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
wasm_dir=$root/testdata/wasm
mkdir -p "$wasm_dir"

# Raw wasm (no WASI) for infinite-loop timeout measurements.
go run "$root/cmd/mkloop" >"$wasm_dir/bonny_loop.wasm"

build_wasip1() {
  pkg=$1
  out=$2
  (cd "$pkg" && GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o "$wasm_dir/$out" .)
}

build_wasip1 "$root/guest/bonny/go/score" bonny_score.wasm
build_wasip1 "$root/guest/bonny/go/alloc" bonny_alloc.wasm
build_wasip1 "$root/guest/bonny/go/abi" bonny_abi.wasm

ext_go=$root/guest/extism/go
(cd "$ext_go" && GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o "$wasm_dir/extism_score_go.wasm" .)
(cd "$ext_go" && GOOS=wasip1 GOARCH=wasm go build -tags loop -buildmode=c-shared -o "$wasm_dir/extism_loop.wasm" .)

echo "WASM guests in $wasm_dir"