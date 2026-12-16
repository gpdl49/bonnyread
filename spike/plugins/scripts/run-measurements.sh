#!/bin/sh
# Runs the RDM-015 measurements and writes raw output to $SPIKE_OUT
# (default: ./results). Usage: run-measurements.sh [section ...]
# Sections: env build tests timeout hang hotpath start throughput interleave size
# (default: all, in that order). Each command is echoed before it runs.
# Benchmarks are sensitive to other load on the machine; the report also
# uses interleaved re-runs (see interleave_* below) to spread drifting load
# evenly over both options.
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
    run tests.txt go test -count=1 -v -run 'TestScoreParity|TestABIRoundtrip|TestMemoryCap|TestPoolDiscardsBrokenInstance|TestGuestFootprint' .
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

# Ten -count=1 passes from one test binary, so both options see the same load.
section_interleave() {
    go test -c -o bin/plugins.test .
    for spec in "hotpath-interleaved|NativeScore|HotPath|1s" "throughput-interleaved|Throughput|1s" \
        "start-interleaved|Start/.*/mode=(cold|cached)\$|5x" "start-interleaved|Start/.*/mode=(instance|pooled)\$|1s"; do
        name=${spec%%|*}
        rest=${spec#*|}
        bench=${rest%|*}
        bt=${rest##*|}
        for _ in 1 2 3 4 5 6 7 8 9 10; do
            ./bin/plugins.test -test.run '^$' -test.bench "$bench" -test.benchtime "$bt" -test.count 1
        done >>"$out/$name.txt"
    done
    benchstat -col /close -filter '/close:(off OR on)' "$out/hotpath-interleaved.txt" | tee "$out/hotpath-interleaved-benchstat.txt"
    benchstat -col /abi "$out/throughput-interleaved.txt" | tee "$out/throughput-interleaved-benchstat.txt"
    benchstat -col /abi "$out/start-interleaved.txt" | tee "$out/start-interleaved-benchstat.txt"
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
        echo "licences (first line of each linked non-std module's LICENSE):"
        for m in $(go list -deps -f '{{with .Module}}{{if .Dir}}{{.Dir}}{{end}}{{end}}' ./cmd/sizecheck/extism | sort -u | grep -v "$root"); do
            f=$(find "$m" -maxdepth 1 -iname 'LICEN*' | head -1)
            echo "  ${m#"$(go env GOMODCACHE)"/}: $(grep -m1 -oE 'Apache License|MIT License|Redistribution and use' "$f" || echo unknown)"
        done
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

sections=${*:-env build tests timeout hang hotpath start throughput interleave size}
for s in $sections; do
    echo "== $s"
    "section_$s"
done
echo "raw output in $out"
