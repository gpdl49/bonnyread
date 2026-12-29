//go:build wasip1

// This WASI reactor exercises ABI v1 without any production data or capabilities.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"strconv"
	"time"
	"unsafe"
)

var (
	version     = "1" // overridden by the host test for ABI negotiation
	inputs      = map[uint32][]byte{}
	output      []byte
	config      json.RawMessage
	initialized int
	held        []byte
)

func init() {
	if version == "spin-init" {
		spin(0, 0)
	}
	initialized++
}

func main() {}

//go:wasmexport bonny_abi
func abi() uint32 {
	n, err := strconv.Atoi(version)
	if err != nil {
		panic(err)
	}
	return uint32(n)
}

//go:wasmexport bonny_alloc
func alloc(length uint32) uint32 {
	data := make([]byte, length)
	addr := pointer(data)
	inputs[addr] = data
	return addr
}

//go:wasmexport bonny_free
func free(ptr, length uint32) {
	data, ok := inputs[ptr]
	if !ok || len(data) != int(length) {
		panic("invalid free")
	}
	if bytes.Equal(data, []byte(`"trap-on-free"`)) {
		panic("synthetic cleanup failure")
	}
	clear(data)
	delete(inputs, ptr)
}

//go:wasmexport bonny_describe
func describe() uint64 {
	data, err := json.Marshal(map[string]int{"abi": int(abi()), "initialized": initialized})
	if err != nil {
		panic(err)
	}
	return respond(data, false)
}

//go:wasmexport bonny_configure
func configure(ptr, length uint32) uint64 {
	config = bytes.Clone(inputs[ptr][:length])
	return respond([]byte(`{"ok":true}`), false)
}

//go:wasmexport bonny_test
func test(ptr, length uint32) uint64 {
	if len(inputs) != 1 || len(inputs[ptr]) != int(length) {
		panic("host leaked an input allocation")
	}
	return respond(config, false)
}

//go:wasmexport bonny_search
func search(ptr, length uint32) uint64 {
	// Aliasing the input deliberately tests the order of copying and freeing.
	return uint64(ptr)<<32 | uint64(length)
}

//go:wasmexport bonny_reject
func reject(uint32, uint32) uint64 { return respond([]byte("synthetic rejection"), true) }

//go:wasmexport bonny_trap
func trap(uint32, uint32) uint64 {
	_, _ = os.Stderr.Write(bytes.Repeat([]byte("x"), 8192))
	panic("synthetic guest failure")
}

//go:wasmexport bonny_spin
func spin(uint32, uint32) uint64 {
	for {
	}
}

//go:wasmexport bonny_grow
func grow(uint32, uint32) uint64 {
	held = make([]byte, 24<<20)
	return respond([]byte("true"), false)
}

//go:wasmexport bonny_bad_result
func badResult(uint32, uint32) uint64 { return uint64(0xffffffff)<<32 | 2 }

//go:wasmexport bonny_not_json
func notJSON(uint32, uint32) uint64 { return respond([]byte("bad JSON"), false) }

//go:wasmexport bonny_wrong_signature
func wrongSignature() uint64 { return 0 }

//go:wasmimport wasi_snapshot_preview1 sock_accept
func sockAccept(fd, flags uint32, newFD *uint32) uint32

//go:wasmexport bonny_wasi
func wasi(ptr, length uint32) uint64 {
	var path string
	if err := json.Unmarshal(inputs[ptr][:length], &path); err != nil {
		panic(err)
	}
	_, readErr := os.ReadFile(path)
	var newFD uint32
	now := time.Now()
	var nonce [16]byte
	_, randomErr := rand.Read(nonce[:])
	data, err := json.Marshal(struct {
		Args, Env    int
		FileDenied   bool
		SocketDenied bool
		Unix         int64
		Monotonic    bool
		Random       bool
	}{
		Args: len(os.Args), Env: len(os.Environ()),
		FileDenied: readErr != nil, SocketDenied: sockAccept(3, 0, &newFD) != 0,
		Unix: now.Unix(), Monotonic: time.Since(now) > 0,
		Random: randomErr == nil && nonce != [16]byte{},
	})
	if err != nil {
		panic(err)
	}
	return respond(data, false)
}

func pointer(data []byte) uint32 { return uint32(uintptr(unsafe.Pointer(&data[0]))) }

func respond(data []byte, failed bool) uint64 {
	output = data
	length := uint32(len(output))
	if failed {
		length |= 1 << 31
	}
	return uint64(pointer(output))<<32 | uint64(length)
}
