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

## Host functions

The SDK wraps every host function of import module `bonny` (PLT-147):
`HTTPDo`, `CaptchaSolve`, `KVGet`/`KVPut`/`KVDelete`, `CacheGet`/`CacheSet`,
`Settings`, `SessionGet`/`SessionSet` (indexer plug-ins), `Log`,
`RegexFind`/`RegexReplace`, `HTMLSelect`, `ParseRelease`,
`ArchiveList`/`ArchiveRead` (zip, RAR and 7z) and `Now`. The host checks every call against the
plug-in's approved grants. A refused grant, an unconfigured service or a
failed operation returns a `*HostError`, and the instance stays usable. Use
the host functions for compute-heavy work such as regex loops and HTML
parsing: they run outside the guest's per-iteration timeout cost (D27).

Calling convention, for other languages:

- Buffered functions are `name(req_ptr, req_len, out_ptr, out_cap) -> i64`.
  The request is JSON. The low 32 bits of the result are the response length,
  with bit 31 marking a UTF-8 error message.
- A response that fits `out_cap` is already at `out_ptr`. A larger one stays
  pending on the host. The guest allocates the full length and calls
  `result_take(ptr, len) -> i32`, which copies it and returns 1. The next host
  call drops a pending response, so an operation never runs twice.
- `now_ms() -> i64` returns wall-clock milliseconds.
- A request or output pointer outside linear memory traps the instance.

Native unit tests set `HostStub` (and `NowStub`) to answer host calls.

## Limits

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

## Conformance kits

First-party plug-ins live under `plugins/`, one Go module each, and must
ship a conformance kit (PLT-153). `plugins/example-subtitles` is the
reference: it uses `http_do`, host-side HTML and regex, and kv. See its
README for the kit format. `go test ./internal/platform/plugins/conformance` builds
every plug-in that has `conformance/kit.json` and replays it in the real
host. The root `go test ./...` in CI includes this test.
