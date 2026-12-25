//go:build !wasip1

package guest

import "unsafe"

// Outside WebAssembly, pointers do not fit in 32 bits. Native builds, used for
// the SDK's unit tests, hand out stable synthetic addresses instead.
var (
	nextAddress uint32 = 8
	addresses          = map[*byte]uint32{}
)

func addressOf(buf []byte) uint32 {
	if cap(buf) == 0 {
		return 0
	}
	key := unsafe.SliceData(buf)
	if address, ok := addresses[key]; ok {
		return address
	}
	address := nextAddress
	nextAddress += (uint32(cap(buf)) + 15) &^ 7
	addresses[key] = address
	return address
}
