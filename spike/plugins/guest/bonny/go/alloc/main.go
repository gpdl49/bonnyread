//go:build wasip1

package main

//go:wasmexport bonny_abi
func bonnyABI() uint32 { return 1 }

var sink [][]byte

//go:wasmexport bonny_fill_memory
func bonnyFillMemory() {
	for {
		sink = append(sink, make([]byte, 65536))
	}
}

func main() {}