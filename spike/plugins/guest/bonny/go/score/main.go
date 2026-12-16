//go:build wasip1

package main

import (
	"unsafe"
)

//go:wasmexport bonny_abi
func bonnyABI() uint32 { return 1 }

var heap = make([]byte, 256*1024)
var heapOff = 64

//go:wasmexport bonny_alloc
func bonnyAlloc(len uint32) uint32 {
	n := int(len)
	if heapOff+n > len(heap) {
		return 0
	}
	ptr := heapOff
	heapOff += n
	return uint32(ptr)
}

//go:wasmexport bonny_free
func bonnyFree(_ uint32, _ uint32) {}

//go:wasmexport bonny_score
func bonnyScore(inputPtr uint32, inputLen uint32) uint64 {
	input := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(inputPtr))), inputLen)
	title, cands, ok := parseInput(input)
	if !ok {
		return 0
	}
	idx, dist := bestCandidate(title, cands)
	out := formatJSON(idx, dist)
	ptr := bonnyAlloc(uint32(len(out)))
	if ptr == 0 {
		return 0
	}
	copy(heap[ptr:ptr+uint32(len(out))], out)
	return (uint64(ptr) << 32) | uint64(len(out))
}

func main() {}

func parseInput(b []byte) ([]byte, [][]byte, bool) {
	var lines [][]byte
	start := 0
	for i := 0; i <= len(b); i++ {
		if i == len(b) || b[i] == '\n' {
			line := trim(b[start:i])
			if len(line) > 0 {
				lines = append(lines, line)
			}
			start = i + 1
		}
	}
	if len(lines) < 2 {
		return nil, nil, false
	}
	return lines[0], lines[1:], true
}

func trim(b []byte) []byte {
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\t') {
		b = b[1:]
	}
	for len(b) > 0 && (b[len(b)-1] == ' ' || b[len(b)-1] == '\t' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}

func bestCandidate(title []byte, cands [][]byte) (int, int) {
	bestIdx, bestDist := 0, 1<<30
	for i, c := range cands {
		d := levenshtein(lower(title), lower(c))
		if d < bestDist {
			bestDist, bestIdx = d, i
		}
	}
	return bestIdx, bestDist
}

func lower(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			out[i] = c + 32
		} else {
			out[i] = c
		}
	}
	return out
}

func levenshtein(a, b []byte) int {
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range b {
		prev[j+1] = j + 1
	}
	for i, ca := range a {
		curr[0] = i + 1
		for j, cb := range b {
			cost := 1
			if ca == cb {
				cost = 0
			}
			curr[j+1] = min(prev[j+1]+1, min(curr[j]+1, prev[j]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func formatJSON(idx, dist int) []byte {
	return []byte(`{"idx":` + itoa(idx) + `,"dist":` + itoa(dist) + `}`)
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := false
	if v < 0 {
		neg = true
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}