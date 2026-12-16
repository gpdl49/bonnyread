package plugins_test

import (
	"context"
	"testing"

	extism "github.com/extism/go-sdk"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/bonnyhost"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/fixtures"
	"github.com/gpdl49/bonnyread/spike/plugins/internal/score"
	spikewasm "github.com/gpdl49/bonnyread/spike/plugins/testdata/wasm"
)

var benchCandidates = fixtures.Candidates(1000)

func BenchmarkHostNativeScore(b *testing.B) {
	title := fixtures.ReleaseTitle
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		score.BestCandidate(title, benchCandidates)
	}
}

func BenchmarkBonnyWazeroCloseOnDone(b *testing.B) {
	benchmarkBonnyScore(b, true)
}

func BenchmarkBonnyWazeroNoCloseOnDone(b *testing.B) {
	benchmarkBonnyScore(b, false)
}

func benchmarkBonnyScore(b *testing.B, closeOnDone bool) {
	if len(spikewasm.BonnyScore) == 0 {
		b.Skip("run ./scripts/build-guests.sh")
	}
	ctx := context.Background()
	payload := fixtures.ScorePayloadLine(fixtures.ReleaseTitle, benchCandidates)
	host, err := bonnyhost.New(ctx, bonnyhost.Config{
		CloseOnContextDone: closeOnDone,
		MemoryLimitPages:   512,
	}, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer host.Close(ctx)
	mod, err := host.Compile(ctx, "score", spikewasm.BonnyScore)
	if err != nil {
		b.Fatal(err)
	}
	inst, err := mod.Instantiate(ctx)
	if err != nil {
		b.Fatal(err)
	}
	defer inst.Close(ctx)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := bonnyhost.PackJSONCall(ctx, inst, "bonny_score", payload); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkExtismScore(b *testing.B) {
	if len(spikewasm.ExtismScoreGo) == 0 {
		b.Skip("run ./scripts/build-guests.sh")
	}
	ctx := context.Background()
	payload := fixtures.ScorePayloadJSON(fixtures.ReleaseTitle, benchCandidates)
	p, err := extism.NewPlugin(ctx, spikewasm.ExtismScoreGo, extism.Manifest{}, nil, extism.PluginConfig{EnableWasi: true})
	if err != nil {
		b.Fatal(err)
	}
	defer p.Close(ctx)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := p.Call("score_subtitles", payload); err != nil {
			b.Fatal(err)
		}
	}
}