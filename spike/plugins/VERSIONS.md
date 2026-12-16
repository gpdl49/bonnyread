# Pinned versions (RDM-015 spike)

| Component | Version | Where pinned / how checked |
| --- | --- | --- |
| Go toolchain | go1.27.5 darwin/arm64 | `go version` |
| wazero | v1.12.0 (2026-05-28) | `go.mod`; `go list -m github.com/tetratelabs/wazero` |
| Extism Go SDK | v1.7.1 (2025-03-02, latest tag) | `go.mod`; `go list -m github.com/extism/go-sdk` |
| Extism kernel (embedded in go-sdk) | v1.7.0 | `extism-runtime.wasm.version` in the go-sdk module |
| Extism Go PDK (guest) | v1.1.3 | `guest/go.mod`; `cd guest && go list -m github.com/extism/go-pdk` |
| benchstat | golang.org/x/perf v0.0.0-20261209194708-331cfee220ce | `go version -m $(command -v benchstat)` |

Extism go-sdk v1.7.1 declares `wazero v1.9.0`; Go's minimal version selection
raises it to v1.12.0 here, so the Extism numbers are for go-sdk v1.7.1 on
wazero v1.12.0.

Guest toolchain: standard Go, `GOOS=wasip1 GOARCH=wasm go build
-buildmode=c-shared` (a WASI reactor using `//go:wasmexport`). TinyGo is not
installed on the measurement host and was not used.

Rust guests were dropped: Rust is optional for the spike, and the earlier
attempt on this host could not build `wasm32-unknown-unknown`
(`E0463: can't find crate for core`). No Rust numbers are reported.
