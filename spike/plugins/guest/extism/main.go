//go:build wasip1

// Command extism is the same guest written against the Extism Go PDK
// (github.com/extism/go-pdk), built with standard Go (GOOS=wasip1,
// -buildmode=c-shared).
package main

import (
	"github.com/extism/go-pdk"

	"github.com/gpdl49/bonnyread/spike/plugins/guest/internal/score"
)

// kvGet is a user host function: key offset in, value offset out (0 when the
// key is absent). Memory lives in the Extism kernel, not in this module.
//
//go:wasmimport extism:host/user kv_get
func kvGet(keyOffset uint64) uint64

type scoreInput struct {
	Title      string   `json:"title"`
	Candidates []string `json:"candidates"`
}

//go:wasmexport score_subtitles
func scoreSubtitles() int32 {
	var req scoreInput
	if err := pdk.InputJSON(&req); err != nil {
		pdk.SetError(err)
		return 1
	}
	if err := pdk.OutputJSON(score.Best(req.Title, req.Candidates)); err != nil {
		pdk.SetError(err)
		return 1
	}
	return 0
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

//go:wasmexport roundtrip
func roundtrip() int32 {
	var req roundtripInput
	if err := pdk.InputJSON(&req); err != nil {
		pdk.SetError(err)
		return 1
	}
	pdk.Log(pdk.LogInfo, "roundtrip key="+req.Key)
	key := pdk.AllocateString(req.Key)
	defer key.Free()
	out := roundtripOutput{Greeting: req.Greeting}
	if off := kvGet(key.Offset()); off != 0 {
		mem := pdk.FindMemory(off)
		out.Value, out.Found = string(mem.ReadBytes()), true
		mem.Free()
	}
	if err := pdk.OutputJSON(out); err != nil {
		pdk.SetError(err)
		return 1
	}
	return 0
}

var hoard [][]byte

type fillInput struct {
	MiB int `json:"mib"`
}

//go:wasmexport fill_memory
func fillMemory() int32 {
	var req fillInput
	if err := pdk.InputJSON(&req); err != nil {
		pdk.SetError(err)
		return 1
	}
	for i := 0; i < req.MiB; i++ {
		b := make([]byte, 1<<20)
		for j := 0; j < len(b); j += 4096 {
			b[j] = 1
		}
		hoard = append(hoard, b)
	}
	_ = pdk.OutputJSON(map[string]int{"held_mib": len(hoard)})
	return 0
}

var spins uint64

//go:wasmexport spin
func spin() int32 {
	for {
		spins++
	}
}

func main() {}
