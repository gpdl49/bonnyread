# Bonnyread Go guest SDK

`github.com/gpdl49/bonnyread/sdk/guest` is the Go SDK for Bonnyread plug-ins
using ABI v1 (`docs/spec/12-platform.md` PLT-141, payload encoding OPN-055,
decision D27). P1 supports Go guests only. This is the only SDK published in
P1.

The module is standalone. It has no dependencies, and the main module does
not import it.

## Build a plug-in

A plug-in is a WASI preview 1 reactor built with the standard Go toolchain:

```sh
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
```

```go
//go:build wasip1

package main

import (
	"encoding/json"

	"github.com/gpdl49/bonnyread/sdk/guest"
)

func init() {
	guest.Register(guest.Plugin{
		Describe:  func() (any, error) { return manifest, nil },
		Configure: func(cfg json.RawMessage) (any, error) { return map[string]bool{"ok": true}, nil },
	})
}

func main() {}

//go:wasmexport bonny_search
func search(ptr, length uint32) uint64 { return guest.Handle(ptr, length, doSearch) }
```

[`examples/synthetic`](examples/synthetic/main.go) is a complete example
that uses synthetic data only.

## Exports

| Export | Provided by | Notes |
| --- | --- | --- |
| `bonny_abi() → u32` | SDK | Returns `1`. |
| `bonny_alloc(len) → ptr` | SDK | Never returns 0, even for `len` 0. |
| `bonny_free(ptr, len)` | SDK | Traps if `ptr`/`len` was not returned by `bonny_alloc`, or was already freed. |
| `bonny_describe() → u64` | SDK, from `Plugin.Describe` | Returns an error result until `Register` has been called. |
| `bonny_configure(ptr, len) → u64` | SDK, from `Plugin.Configure` | |
| `bonny_<operation>(ptr, len) → u64` | plug-in, through `Handle` or `HandleRaw` | One per kind operation. |
| `bonny_test(ptr, len) → u64` | plug-in, optional | |

The host runs `_initialize` once per instance, and that runs the plug-in's
`init` functions. `main` is never called.

## Contract

- **Results.** A result is packed as `ptr << 32 | len`. Bit 31 of `len` set
  means the payload is a UTF-8 error message. Otherwise it is JSON.
- **Request buffers** come from `bonny_alloc` and belong to the host until
  it calls `bonny_free`. The SDK pins them, so the garbage collector keeps
  them alive. Handlers receive a copy, so a plug-in may keep its input after
  the call.
- **Result buffers** belong to the guest. The SDK keeps one result alive
  until the next result on the instance replaces it. The host must copy a
  result before calling back into the guest.
- **Errors.** An error from a handler, an input that fails to decode, a
  result that fails to encode, or invalid JSON from `HandleRaw` becomes an
  error result. The instance stays usable. An empty message becomes
  `plug-in error`.
- **Panics** are not recovered. A panic traps the instance, and the host
  must discard it (PLT-141). Use a panic only when the instance's state can no
  longer be trusted.
- **Concurrency.** An instance is single-threaded and the host serializes
  calls, so the SDK uses no locks.
- `HeldBuffers()` returns the number of host buffers that have not been
  freed. It is 1 during a call. Plug-in self-tests can use it to detect a
  host that leaks buffers.

## Limits

- Host functions in import module `bonny`, such as `http_do` and the `kv_*`
  functions (PLT-147), are not wrapped yet. The P1 host does not provide
  them. When it does, the SDK will add bindings that follow the retry
  convention: the guest provides a buffer, the host returns the full length,
  and the guest retries with a larger buffer if needed.
- Message schemas for each kind are not part of the SDK. The plug-in
  defines the Go types it passes to `Handle`.
- Only standard Go builds with `GOOS=wasip1` are covered. TinyGo is
  untested.

## Checks

```sh
cd sdk/guest
go vet ./... && go test ./...
GOOS=wasip1 GOARCH=wasm go vet ./...
GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o "$TMPDIR/synthetic.wasm" ./examples/synthetic
```

The unit tests run natively. They follow the host's call order
(`bonny_alloc`, write the request, call the operation, read the result,
`bonny_free`) and use synthetic addresses in place of linear-memory
pointers. The `go` job in `.github/workflows/check.yaml` runs these checks;
root `./scripts/check` does not cover this nested module.
