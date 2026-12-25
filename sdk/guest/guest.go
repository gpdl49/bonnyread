// Package guest is the Bonnyread plug-in guest SDK for Go, for ABI v1
// (docs/spec/12-platform.md PLT-141, OPN-055).
//
// Build a plug-in as a WASI reactor with the standard Go toolchain:
//
//	GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o plugin.wasm .
//
// Importing this package exports bonny_abi, bonny_alloc, bonny_free,
// bonny_describe and bonny_configure. Call [Register] from an init function
// so the host's _initialize call sets up the plug-in. Each kind operation,
// and the optional bonny_test, is a //go:wasmexport function in the plug-in
// that forwards its arguments to [Handle] or [HandleRaw]:
//
//	//go:wasmexport bonny_search
//	func search(ptr, length uint32) uint64 { return guest.Handle(ptr, length, doSearch) }
//
// Memory ownership follows the host contract. A buffer from bonny_alloc
// belongs to the host until the host passes it to bonny_free; handlers get a
// copy of its bytes, so they may keep the input. A result belongs to the
// guest and stays valid until the next result on the instance; the host
// copies it before calling bonny_free. A returned error becomes a result with
// bit 31 of the length set and keeps the instance usable. A panic traps the
// instance, which the host must discard.
//
// An instance is single-threaded and the host serializes calls, so the SDK
// uses no locks. The host functions of import module bonny are wrapped in
// host.go; see [HTTPDo] and its siblings.
package guest

import (
	"bytes"
	"encoding/json"
	"errors"
)

// ABIVersion is the ABI version returned by bonny_abi.
const ABIVersion = 1

const (
	errorFlag = 1 << 31
	// maxLength is the largest payload a packed result can describe.
	maxLength = errorFlag - 1
	// defaultErrorMessage replaces an empty error message so the host always
	// gets a readable reason.
	defaultErrorMessage = "plug-in error"
)

// Plugin holds the callbacks behind bonny_describe and bonny_configure.
type Plugin struct {
	// Describe returns the manifest. The SDK encodes it as JSON.
	Describe func() (any, error)
	// Configure receives the configuration JSON and returns a JSON-encodable
	// acknowledgement.
	Configure func(json.RawMessage) (any, error)
}

var (
	registered *Plugin
	// pinned holds the buffers returned by bonny_alloc, keyed by address,
	// until bonny_free. Keeping them here also keeps them reachable by the
	// garbage collector.
	pinned = map[uint32][]byte{}
	// result keeps the current result reachable until the next one.
	result []byte
)

// Register installs the plug-in's describe and configure callbacks. Call it
// once, from an init function. It panics if called twice or with a nil
// callback, which traps _initialize so the host rejects the instance.
func Register(p Plugin) {
	if registered != nil {
		panic("guest: Register called twice")
	}
	if p.Describe == nil || p.Configure == nil {
		panic("guest: Register needs Describe and Configure")
	}
	registered = &p
}

// HeldBuffers reports how many host-owned request buffers the guest holds,
// that is, bonny_alloc calls without a matching bonny_free. During an
// operation it is normally 1, the current input. It is a diagnostic for
// plug-in self-tests.
func HeldBuffers() int { return len(pinned) }

// Handle decodes the input buffer at ptr as JSON into In, calls fn and
// returns its result as a packed ABI v1 result. A decode error, an error from
// fn or an encode error returns an error result.
func Handle[In, Out any](ptr, length uint32, fn func(In) (Out, error)) uint64 {
	data, err := input(ptr, length)
	if err != nil {
		return fail(err)
	}
	var in In
	if err := json.Unmarshal(data, &in); err != nil {
		return fail(errors.New("decode input: " + err.Error()))
	}
	out, err := fn(in)
	if err != nil {
		return fail(err)
	}
	return succeed(out)
}

// HandleRaw passes the input bytes to fn unchanged and returns fn's output,
// which must be valid JSON; invalid output becomes an error result.
func HandleRaw(ptr, length uint32, fn func(json.RawMessage) (json.RawMessage, error)) uint64 {
	data, err := input(ptr, length)
	if err != nil {
		return fail(err)
	}
	out, err := fn(data)
	if err != nil {
		return fail(err)
	}
	if !json.Valid(out) {
		return fail(errors.New("plug-in returned invalid JSON"))
	}
	return respond(bytes.Clone(out), false)
}

func alloc(length uint32) uint32 {
	// A spare byte of capacity gives a zero-length buffer a non-zero address.
	buf := make([]byte, length, length+1)
	ptr := addressOf(buf)
	pinned[ptr] = buf
	return ptr
}

func free(ptr, length uint32) {
	buf, ok := pinned[ptr]
	if !ok || uint32(len(buf)) != length {
		// The host freed something it does not own: its view of guest memory
		// is wrong, so trap and let it discard the instance.
		panic("guest: bonny_free of a buffer not returned by bonny_alloc")
	}
	delete(pinned, ptr)
}

func describe() uint64 {
	if registered == nil {
		return fail(errors.New("plug-in did not call guest.Register"))
	}
	manifest, err := registered.Describe()
	if err != nil {
		return fail(err)
	}
	return succeed(manifest)
}

func configure(ptr, length uint32) uint64 {
	if registered == nil {
		return fail(errors.New("plug-in did not call guest.Register"))
	}
	return HandleRaw(ptr, length, func(config json.RawMessage) (json.RawMessage, error) {
		ack, err := registered.Configure(config)
		if err != nil {
			return nil, err
		}
		return json.Marshal(ack)
	})
}

// input copies the request bytes so a handler can keep them after the host
// frees the buffer.
func input(ptr, length uint32) ([]byte, error) {
	buf, ok := pinned[ptr]
	if !ok || uint32(len(buf)) < length {
		return nil, errors.New("input was not allocated by bonny_alloc")
	}
	return bytes.Clone(buf[:length]), nil
}

func succeed(v any) uint64 {
	data, err := json.Marshal(v)
	if err != nil {
		return fail(errors.New("encode result: " + err.Error()))
	}
	if len(data) > maxLength {
		return fail(errors.New("result exceeds the ABI v1 length limit"))
	}
	return respond(data, false)
}

func fail(err error) uint64 {
	msg := []byte(err.Error())
	if len(msg) == 0 {
		msg = []byte(defaultErrorMessage)
	}
	if len(msg) > maxLength {
		msg = msg[:maxLength]
	}
	return respond(msg, true)
}

// respond replaces the current result and packs ptr << 32 | len, with bit 31
// of len marking an error message.
func respond(data []byte, failed bool) uint64 {
	result = data
	length := uint64(len(data))
	if failed {
		length |= errorFlag
	}
	return uint64(addressOf(data))<<32 | length
}
