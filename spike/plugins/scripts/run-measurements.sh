#!/bin/sh
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
report=${BB_THREAD_STORAGE:-/tmp}/report.md
cd "$root"

./scripts/build-guests.sh

{
  echo "# RDM-015 plug-in host spike report"
  echo
  echo "Base SHA: \$(git -C \"$(CDPATH='' cd -- "$root/../.." && pwd)\" rev-parse HEAD)"
  echo "Host: \$(uname -srmp) Go \$(go version | awk '{print $3}')"
  echo
  echo "## Commands"
  echo
  echo '```sh'
  echo "cd spike/plugins && ./scripts/run-measurements.sh"
  echo '```'
  echo
  echo "## Test output"
  echo
  echo '```'
  go test ./... -count=1 -v
  echo '```'
  echo
  echo "## Benchmarks (count=10)"
  echo
  bench_out=$(mktemp)
  go test -bench='Benchmark.*Score' -benchtime=1000x -count=10 ./... 2>&1 | tee "$bench_out")
  echo '```'
  cat "$bench_out"
  echo '```'
  echo
  echo "## benchstat"
  echo
  if command -v benchstat >/dev/null 2>&1; then
    echo '```'
    benchstat "$bench_out"
    echo '```'
  else
    echo "benchstat not installed; run: go install golang.org/x/perf/cmd/benchstat@latest"
  fi
} >"$report"

echo "Wrote $report"