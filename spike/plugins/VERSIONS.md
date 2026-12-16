# Pinned spike dependencies

| Component | Version | Pin command |
| --- | --- | --- |
| Go toolchain | 1.27.5 | `go version` |
| wazero | v1.12.0 | `go list -m github.com/tetratelabs/wazero` |
| Extism Go SDK | v1.7.1 | `go list -m github.com/extism/go-sdk` |
| rustc | 1.100.1 | `rustc --version` |
| extism-pdk (Rust guest) | 1.4.1 | `cargo tree -p extism-pdk` in `guest/extism-rust/` |
| extism/go-pdk (Go guest) | v1.0.0 | `go list -m github.com/extism/go-pdk` in `guest/extism-go/` |

TinyGo is not installed on the measurement host; the Go guest uses `GOOS=wasip1 GOARCH=wasm` with `github.com/extism/go-pdk`.

Rust `wasm32-unknown-unknown` guests were **not** built after one retry (`E0463: can't find crate for core` with Homebrew `cargo`); `guest/**/rust/` trees are reference-only.