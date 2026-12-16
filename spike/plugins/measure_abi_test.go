package plugins_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	extism "github.com/extism/go-sdk"

	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
)

// TestScoreParity: both guests agree with the host-native reference.
func TestScoreParity(t *testing.T) {
	cands := fixtures.Candidates(1000)
	want := fixtures.NativeBest(fixtures.ReleaseTitle, cands)
	for _, abi := range abis {
		t.Run(abi, func(t *testing.T) {
			ctx := context.Background()
			p := load(t, ctx, abi, hostCfg{closeOnDone: true})
			defer p.close(ctx)
			inst, err := p.instance(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer inst.close(ctx)
			out, err := inst.call(ctx, "score", fixtures.ScorePayload(1000))
			if err != nil {
				t.Fatal(err)
			}
			var got fixtures.ScoreResult
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if got != want {
				t.Fatalf("got %+v want %+v", got, want)
			}
			t.Logf("RESULT parity abi=%s result=%s", abi, out)
			if abi == abiBonny {
				out2, err := inst.call(ctx, "score-host", fixtures.ScorePayload(1000))
				if err != nil {
					t.Fatal(err)
				}
				if string(out2) != string(out) {
					t.Fatalf("score-host %s != score %s", out2, out)
				}
			}
		})
	}
}

// TestABIRoundtrip: UTF-8 strings and JSON in and out, a log host function
// and a key-value read host function (measurement 5).
func TestABIRoundtrip(t *testing.T) {
	// Pin Extism's process-global log level; without it guest logs are dropped.
	extism.SetLogLevel(extism.LogLevelInfo)
	const long = "eng-forced-sdh-hearing-impaired" // > 16 bytes: exercises the bonny retry path
	for _, abi := range abis {
		t.Run(abi, func(t *testing.T) {
			ctx := context.Background()
			logs := &logSink{}
			p := load(t, ctx, abi, hostCfg{closeOnDone: true, kv: map[string]string{"lang": long}, logs: logs})
			defer p.close(ctx)
			inst, err := p.instance(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer inst.close(ctx)
			type out struct {
				Greeting string `json:"greeting"`
				Value    string `json:"value"`
				Found    bool   `json:"found"`
			}
			for _, tc := range []struct {
				in   string
				want out
			}{
				{`{"key":"lang","greeting":"héllo ✓ 字幕"}`, out{"héllo ✓ 字幕", long, true}},
				{`{"key":"missing","greeting":""}`, out{"", "", false}},
			} {
				b, err := inst.call(ctx, "roundtrip", []byte(tc.in))
				if err != nil {
					t.Fatal(err)
				}
				var got out
				if err := json.Unmarshal(b, &got); err != nil {
					t.Fatalf("%v: %s", err, b)
				}
				if got != tc.want {
					t.Fatalf("got %+v want %+v", got, tc.want)
				}
			}
			if !slices.ContainsFunc(logs.all(), func(s string) bool { return strings.Contains(s, "roundtrip key=lang") }) {
				t.Fatalf("guest log not received: %q", logs.all())
			}
			// A guest-reported error leaves the instance usable.
			_, gerr := inst.call(ctx, "roundtrip", []byte(`not json`))
			if gerr == nil {
				t.Fatal("malformed input accepted")
			}
			if _, err := inst.call(ctx, "score", fixtures.ScorePayload(10)); err != nil {
				t.Fatalf("instance unusable after a guest error: %v", err)
			}
			t.Logf("RESULT abi abi=%s logs=%q guest_error=%q", abi, logs.all(), gerr)
		})
	}
}
