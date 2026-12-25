//go:build wasip1

package guest

import "unsafe"

// addressOf returns the linear-memory address of buf's backing array. The Go
// garbage collector does not move objects, so the address stays valid while
// the buffer is reachable.
func addressOf(buf []byte) uint32 {
	if cap(buf) == 0 {
		return 0
	}
	return uint32(uintptr(unsafe.Pointer(unsafe.SliceData(buf))))
}

//go:wasmexport bonny_abi
func bonnyABI() uint32 { return ABIVersion }

//go:wasmexport bonny_alloc
func bonnyAlloc(length uint32) uint32 { return alloc(length) }

//go:wasmexport bonny_free
func bonnyFree(ptr, length uint32) { free(ptr, length) }

//go:wasmexport bonny_describe
func bonnyDescribe() uint64 { return describe() }

//go:wasmexport bonny_configure
func bonnyConfigure(ptr, length uint32) uint64 { return configure(ptr, length) }
