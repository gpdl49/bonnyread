// Package wasm exposes guest modules produced by scripts/build-guests.sh.
package wasm

import (
	"os"
	"path/filepath"
	"runtime"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/wasmbytes"
)

// BonnyLoop is a raw wasm module (no WASI) for timeout tests.
var BonnyLoop = wasmbytes.BonnyLoopWasm

var (
	// Populated from disk when build-guests.sh has been run (go test -C spike/plugins).
	BonnyAlloc       = mustReadBuilt("bonny_alloc.wasm")
	BonnyScore       = mustReadBuilt("bonny_score.wasm")
	BonnyABI         = mustReadBuilt("bonny_abi.wasm")
	ExtismScoreGo    = mustReadBuilt("extism_score_go.wasm")
	ExtismLoop       = mustReadBuilt("extism_loop.wasm")
)

func mustReadBuilt(name string) []byte {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		panic("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(file), name)
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return b
}

// GuestsBuilt reports whether wasip1 guest artifacts are present.
func GuestsBuilt() bool {
	return len(BonnyScore) > 0 && len(ExtismScoreGo) > 0
}