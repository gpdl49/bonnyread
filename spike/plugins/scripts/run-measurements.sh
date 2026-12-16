#!/bin/sh
# Runs the RDM-015 measurements and writes raw output to $SPIKE_OUT
# (default: ./results). Usage: run-measurements.sh [section ...]
# Sections: env build tests timeout hang hotpath start throughput size
# (default: all, in that order). Each command is echoed before it runs.
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
out=${SPIKE_OUT:-$root/results}
mkdir -p "$out" "$root/bin"
cd "$root"

run() { # run <file> <command...>
    f=$out/$1
    shift
    printf '$ %s\n' "$*" | tee "$f"
    "$@" 2>&1 | tee -a "$f"
}

section_env() {
    {
        echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
        echo "commit: $(git rev-parse HEAD)"
        echo "host: $(uname -srm) $(sysctl -n machdep.cpu.brand_string 2>/dev/null || true) ncpu=$(sysctl -n hw.ncpu 2>/dev/null || nproc)"
        go version
        go list -m github.com/tetratelabs/wazero github.com/extism/go-sdk
        (cd guest && go list -m github.com/extism/go-pdk)
        go version -m "$(command -v benchstat)" | sed -n '2p;3p'
    } | tee "$out/env.txt"
}

section_build() {
    run build.txt ./scripts/build-guests.sh
}

section_tests() {
    run tests.txt go test -count=1 -v -run 'TestScoreParity|TestABIRoundtrip|TestMemoryCap|TestPoolDiscardsBrokenInstance' .
    run tests-guest.txt sh -c 'cd guest && go test -count=1 ./... && GOOS=wasip1 GOARCH=wasm go vet ./...'
}

section_timeout() {
    run timeout.txt go test -count=1 -v -run TestTimeout .
}

section_hang() {
    go build -o bin/hangprobe ./cmd/hangprobe
    : >"$out/hang.txt"
    for abi in bonny extism; do
        for c in false true; do
            run hang-$abi-$c.txt sh -c "timeout 15 ./bin/hangprobe -abi $abi -close=$c -deadline 3s; echo exit=\$?"
            cat "$out/hang-$abi-$c.txt" >>"$out/hang.txt"
        done
    done
}

section_hotpath() {
    run hotpath.txt go test -run '^$' -bench 'NativeScore|HotPath' -count=10 .
    run hotpath-benchstat.txt benchstat -col /close "$out/hotpath.txt"
}

section_start() {
    run start-cold.txt go test -run '^$' -bench 'Start/.*/mode=(cold|cached)$' -benchtime=5x -count=10 .
    run start-warm.txt go test -run '^$' -bench 'Start/.*/mode=(instance|pooled)$' -count=10 .
    run start-benchstat.txt benchstat -col /abi "$out/start-cold.txt" "$out/start-warm.txt"
}

section_throughput() {
    run throughput.txt go test -run '^$' -bench 'Throughput' -count=10 .
    run throughput-benchstat.txt benchstat -col /abi "$out/throughput.txt"
}

section_size() {
    {
        for p in baseline bonny extism; do
            go build -trimpath -o "bin/size-$p" "./cmd/sizecheck/$p"
            go build -trimpath -ldflags='-s -w' -o "bin/size-$p-stripped" "./cmd/sizecheck/$p"
            echo "binary $p bytes=$(wc -c <"bin/size-$p" | tr -d ' ') stripped_bytes=$(wc -c <"bin/size-$p-stripped" | tr -d ' ')"
            echo "packages $p total=$(go list -deps "./cmd/sizecheck/$p" | wc -l | tr -d ' ') non_std=$(go list -deps -f '{{if not .Standard}}{{.ImportPath}}{{end}}' "./cmd/sizecheck/$p" | grep -c . || true)"
            echo "modules $p: $(go list -deps -f '{{with .Module}}{{.Path}}@{{.Version}}{{end}}' "./cmd/sizecheck/$p" | sort -u | grep -v '^github.com/gpdl49' | tr '\n' ' ')"
        done
        echo "go list -m all (spike module, includes test-only deps):"
        go list -m all | sed 's/^/  /'
        echo "bonnyread main module already requires (overlap check):"
        (cd ../.. && go list -m all | grep -E 'wazero|extism|protobuf|opentelemetry|observe-sdk|gobwas|demangle|wabin' | sed 's/^/  /' || echo "  none")
        echo "guest wasm sizes:"
        wc -c testdata/wasm/*.wasm | sed 's/^/  /'
        echo "source lines (non-blank, non-comment):"
        for f in bonnyhost/host.go extismhost/host.go guest/bonny/main.go guest/extism/main.go; do
            echo "  $f $(grep -cvE '^\s*(//|$)' "$f")"
        done
    } 2>&1 | tee "$out/size.txt"
}

sections=${*:-env build tests timeout hang hotpath start throughput size}
for s in $sections; do
    echo "== $s"
    "section_$s"
done
echo "raw output in $out"
