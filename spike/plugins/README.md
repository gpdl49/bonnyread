# RDM-015 plug-in host spike

Compares the **Extism Go SDK** with a **custom ABI on wazero** ("Bonny ABI
v1") for the plug-in host in `docs/design/runtime.md` §3.12 (open questions 1
and 6, OPN-065 and OPN-070). Spike code only: nothing here is imported by the
main module.

## Layout

| Path | What |
| --- | --- |
| `bonnyhost/` | Custom ABI host: one wazero runtime per plug-in, `bonny_alloc` + `bonny_call(fn, ptr, len)`, host imports `log`, `kv_get`, `distance`. |
| `extismhost/` | Thin wrapper over `extism.CompiledPlugin` with the same surface, `kv_get` as a user host function. |
| `internal/pool/` | Fixed-size instance pool; any call error discards the instance. |
| `guest/` | Separate module with both guests (standard Go, `GOOS=wasip1`) sharing `guest/internal/score`. |
| `*_test.go` | Measurements (tests log `RESULT` lines) and benchmarks. |
| `cmd/hangprobe/` | Shows what a non-interruptible guest does to the host process. |
| `cmd/sizecheck/` | Binary-size and dependency probes. |

## Run

```sh
cd spike/plugins
./scripts/build-guests.sh            # testdata/wasm/{bonny,extism}.wasm
go test ./...                        # functional checks (needs the guests)
SPIKE_OUT=/tmp/rdm015 ./scripts/run-measurements.sh   # everything, about 45 min
./scripts/run-measurements.sh timeout hang            # or single sections
```

`run-measurements.sh` echoes every command and writes its raw output to
`$SPIKE_OUT`. `benchstat` comes from `go install golang.org/x/perf/cmd/benchstat@latest`.
Versions are in [VERSIONS.md](VERSIONS.md).
