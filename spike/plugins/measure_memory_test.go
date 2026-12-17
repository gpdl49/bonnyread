package plugins_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
)

// capPages is the per-plug-in memory cap under test: 512 pages = 32 MiB.
const capPages = 512

// TestMemoryCap: a guest that allocates past its cap fails cleanly and the
// host keeps running (measurement 2).
func TestMemoryCap(t *testing.T) {
	for _, abi := range abis {
		t.Run(abi, func(t *testing.T) {
			ctx := context.Background()
			stderr := &bytes.Buffer{}
			p := load(t, ctx, abi, hostCfg{closeOnDone: true, memPages: capPages, stderr: stderr})
			defer p.close(ctx)
			inst, err := p.instance(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// Control: 8 MiB fits under the cap.
			if _, err := inst.call(ctx, "fill", []byte(`{"mib":8}`)); err != nil {
				t.Fatalf("8 MiB under a 32 MiB cap failed: %v", err)
			}
			// Past the cap.
			start := time.Now()
			_, overErr := inst.call(ctx, "fill", []byte(`{"mib":64}`))
			failAfter := time.Since(start)
			if overErr == nil {
				t.Fatal("64 MiB under a 32 MiB cap succeeded")
			}
			_, errAgain := inst.call(ctx, "score", fixtures.ScorePayload(10))
			inst.close(ctx)

			// Oversized input: 40 MiB of JSON into a 32 MiB guest.
			inst2, err2 := p.instance(ctx)
			if err2 != nil {
				t.Fatal(err2)
			}
			big := bigScorePayload(40 << 20)
			_, bigErr := inst2.call(ctx, "score", big)
			inst2.close(ctx)

			// Host health: a fresh instance in the same plug-in works.
			fresh, err := p.instance(ctx)
			if err != nil {
				t.Fatalf("host unhealthy after guest OOM: %v", err)
			}
			out, err := fresh.call(ctx, "score", fixtures.ScorePayload(1000))
			if err != nil {
				t.Fatalf("fresh instance failed after guest OOM: %v", err)
			}
			fresh.close(ctx)
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			t.Logf("RESULT memory abi=%s cap_pages=%d guest_min_pages=%d over_cap_err=%q fail_after=%s same_instance_after=%q oversized_input_err=%v fresh_instance_ok=%t host_heap_inuse_mib=%.1f guest_stderr=%q",
				abi, capPages, p.minPages(), errStr(overErr), failAfter, errStr(errAgain), errStr(bigErr), len(out) > 0, float64(ms.HeapInuse)/(1<<20), firstLine(stderr))
		})
	}
}

func errStr(err error) string {
	if err == nil {
		return "<nil>"
	}
	return err.Error()
}

func bigScorePayload(size int) []byte {
	cands := make([]string, 0, size/64)
	n := 0
	for i := 0; n < size; i++ {
		c := fmt.Sprintf("Dune.Part.Two.2024.candidate.%010d.padpadpadpadpadpadpad.srt", i)
		cands = append(cands, c)
		n += len(c) + 3
	}
	b, _ := json.Marshal(fixtures.ScoreRequest{Title: fixtures.ReleaseTitle, Candidates: cands})
	return b
}
