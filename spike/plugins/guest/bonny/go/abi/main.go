//go:build wasip1

package main

import "unsafe"

//go:wasmimport bonny log
func hostLog(level int32, ptr int32, length int32)

//go:wasmimport bonny kv_set
func kvSet(keyPtr, keyLen, valPtr, valLen int32) int32

//go:wasmimport bonny kv_get
func kvGet(keyPtr, keyLen, outPtr, outCap int32) int64

var heap = make([]byte, 32*1024)
var heapOff = 64

//go:wasmexport bonny_abi
func bonnyABI() uint32 { return 1 }

//go:wasmexport bonny_alloc
func bonnyAlloc(len uint32) uint32 {
	n := int(len)
	if heapOff+n > len(heap) {
		return 0
	}
	p := heapOff
	heapOff += n
	return uint32(p)
}

//go:wasmexport bonny_free
func bonnyFree(_ uint32, _ uint32) {}

//go:wasmexport bonny_roundtrip
func bonnyRoundtrip(inputPtr, inputLen uint32) uint64 {
	input := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(inputPtr))), inputLen)
	key, val, ok := parseKVJSON(input)
	if !ok {
		return 0
	}
	msg := []byte("roundtrip")
	hostLog(2, int32(uintptr(unsafe.Pointer(&msg[0]))), int32(len(msg)))
	if kvSet(
		int32(uintptr(unsafe.Pointer(&key[0]))), int32(len(key)),
		int32(uintptr(unsafe.Pointer(&val[0]))), int32(len(val)),
	) != 0 {
		return 0
	}
	scratch := bonnyAlloc(256)
	if scratch == 0 {
		return 0
	}
	packed := kvGet(
		int32(uintptr(unsafe.Pointer(&key[0]))), int32(len(key)),
		int32(scratch), 256,
	)
	outLen := uint32(packed & 0xffff_ffff)
	outPtr := uint32(packed >> 32)
	if outLen == 0 || outPtr == 0 {
		return 0
	}
	read := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(outPtr))), outLen)
	dst := bonnyAlloc(outLen)
	if dst == 0 {
		return 0
	}
	copy(heap[dst:dst+outLen], read)
	return (uint64(dst) << 32) | uint64(outLen)
}

func main() {}

func parseKVJSON(b []byte) ([]byte, []byte, bool) {
	keyMark := []byte(`"key":"`)
	valMark := []byte(`"value":"`)
	ks := find(b, keyMark)
	vs := find(b, valMark)
	if ks < 0 || vs < 0 {
		return nil, nil, false
	}
	ks += len(keyMark)
	vs += len(valMark)
	ke := findQuote(b[ks:])
	ve := findQuote(b[vs:])
	if ke < 0 || ve < 0 {
		return nil, nil, false
	}
	return b[ks : ks+ke], b[vs : vs+ve], true
}

func find(hay, needle []byte) int {
	for i := 0; i+len(needle) <= len(hay); i++ {
		ok := true
		for j := range needle {
			if hay[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

func findQuote(b []byte) int {
	for i, c := range b {
		if c == '"' {
			return i
		}
	}
	return -1
}