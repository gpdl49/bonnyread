# RDM-015 plug-in host spike

Compares **Extism Go SDK** (`github.com/extism/go-sdk v1.7.1`) with a **custom Bonny ABI on wazero** (`github.com/tetratelabs/wazero v1.12.0`).

## Build guests

```sh
cd spike/plugins
chmod +x scripts/build-guests.sh
./scripts/build-guests.sh
```

## Run measurements

```sh
go test ./... -count=1 -v
go test -bench=Benchmark -benchtime=1000x -count=10 ./...
benchstat <(go test -bench=Benchmark -benchtime=1000x -count=10 ./... 2>/dev/null | grep -E '^Benchmark')
```

Evidence level: **spike code and test harness implemented**; numbers land in `$BB_THREAD_STORAGE/report.md` after the commands above succeed on the thread host.

```sh
# from repo root — spike module only
cd spike/plugins && go test ./...
```