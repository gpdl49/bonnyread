//go:build wasip1

// Command bonny is a guest for the custom "Bonny ABI v1" proposed in
// docs/design/runtime.md §3.12: alloc/free exports, one bonny_call(fn, ptr,
// len) entry point, JSON over linear memory and a small set of host imports.
//
// Build: GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared (a reactor:
// the host must call _initialize once, then any export).
package main

import (
	"encoding/json"
	"unsafe"

	"github.com/gpdl49/bonnyread/spike/plugins/guest/internal/score"
)

// Function ids accepted by bonny_call.
const (
	fnScore     = 1
	fnRoundtrip = 2
	fnFill      = 3
	fnSpin      = 4
	fnScoreHost = 5 // same as fnScore, distance computed by a host function
)

// errFlag is set in the length half of bonny_call's packed result when the
// payload is an error message instead of a JSON result.
const errFlag = 1 << 31

//go:wasmimport bonny log
func hostLog(level, ptr, length uint32)

// hostKVGet copies the value for key into out (up to outCap bytes) and
// returns its full length, or -1 when the key is absent. When the value is
// longer than outCap nothing is copied and the caller retries.
//
//go:wasmimport bonny kv_get
func hostKVGet(keyPtr, keyLen, outPtr, outCap uint32) int64

// hostDistance is a host-side case-insensitive Levenshtein distance: the
// "move the hot loop into a host capability" variant.
//
//go:wasmimport bonny distance
func hostDistance(aPtr, aLen, bPtr, bLen uint32) uint32

// pinned keeps buffers handed to the host reachable. Ownership rules:
// bonny_alloc's buffer belongs to the host until it is passed to bonny_call,
// which takes ownership and frees it. bonny_call's result stays valid until
// the next bonny_call on the same instance.
var pinned = map[uint32][]byte{}

var lastOut uint32

func addr(b []byte) uint32 {
	if len(b) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(&b[0])))
}

func pin(b []byte) uint32 {
	if len(b) == 0 {
		b = make([]byte, 1)[:0:1]
		p := uint32(uintptr(unsafe.Pointer(unsafe.SliceData(b))))
		pinned[p] = b
		return p
	}
	p := addr(b)
	pinned[p] = b
	return p
}

//go:wasmexport bonny_abi_version
func bonnyABIVersion() uint32 { return 1 }

//go:wasmexport bonny_alloc
func bonnyAlloc(size uint32) uint32 { return pin(make([]byte, size)) }

//go:wasmexport bonny_free
func bonnyFree(ptr uint32) { delete(pinned, ptr) }

//go:wasmexport bonny_call
func bonnyCall(fn, ptr, length uint32) uint64 {
	in := pinned[ptr]
	if uint32(len(in)) < length {
		return fail("input not allocated with bonny_alloc")
	}
	in = in[:length]
	delete(pinned, ptr)
	var out any
	var err error
	switch fn {
	case fnScore:
		out, err = callScore(in)
	case fnRoundtrip:
		out, err = callRoundtrip(in)
	case fnFill:
		out, err = callFill(in)
	case fnSpin:
		spin()
	case fnScoreHost:
		out, err = callScoreHost(in)
	default:
		return fail("unknown function")
	}
	if err != nil {
		return fail(err.Error())
	}
	b, err := json.Marshal(out)
	if err != nil {
		return fail(err.Error())
	}
	return result(b, 0)
}

func fail(msg string) uint64 { return result([]byte(msg), errFlag) }

func result(b []byte, flag uint64) uint64 {
	delete(pinned, lastOut)
	lastOut = pin(b)
	return uint64(lastOut)<<32 | uint64(len(b)) | flag
}

type scoreInput struct {
	Title      string   `json:"title"`
	Candidates []string `json:"candidates"`
}

func callScore(in []byte) (any, error) {
	var req scoreInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, err
	}
	return score.Best(req.Title, req.Candidates), nil
}

func callScoreHost(in []byte) (any, error) {
	var req scoreInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, err
	}
	title := []byte(req.Title)
	r := score.Result{Index: -1, Distance: 1 << 30, Scored: len(req.Candidates)}
	for i, c := range req.Candidates {
		cb := []byte(c)
		d := int(hostDistance(addr(title), uint32(len(title)), addr(cb), uint32(len(cb))))
		if d < r.Distance {
			r.Index, r.Distance = i, d
		}
	}
	return r, nil
}

type roundtripInput struct {
	Key      string `json:"key"`
	Greeting string `json:"greeting"`
}

type roundtripOutput struct {
	Greeting string `json:"greeting"`
	Value    string `json:"value"`
	Found    bool   `json:"found"`
}

func callRoundtrip(in []byte) (any, error) {
	var req roundtripInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, err
	}
	msg := []byte("roundtrip key=" + req.Key)
	hostLog(1, addr(msg), uint32(len(msg)))
	key := []byte(req.Key)
	buf := make([]byte, 16) // deliberately small to exercise the retry path
	n := hostKVGet(addr(key), uint32(len(key)), addr(buf), uint32(len(buf)))
	if n > int64(len(buf)) {
		buf = make([]byte, n)
		n = hostKVGet(addr(key), uint32(len(key)), addr(buf), uint32(len(buf)))
	}
	out := roundtripOutput{Greeting: req.Greeting}
	if n >= 0 {
		out.Value, out.Found = string(buf[:n]), true
	}
	return out, nil
}

var hoard [][]byte

type fillInput struct {
	MiB int `json:"mib"`
}

func callFill(in []byte) (any, error) {
	var req fillInput
	if err := json.Unmarshal(in, &req); err != nil {
		return nil, err
	}
	for i := 0; i < req.MiB; i++ {
		b := make([]byte, 1<<20)
		for j := 0; j < len(b); j += 4096 {
			b[j] = 1
		}
		hoard = append(hoard, b)
	}
	return map[string]int{"held_mib": len(hoard)}, nil
}

var spins uint64

func spin() {
	for {
		spins++
	}
}

func main() {}
