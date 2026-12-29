package simulate

import (
	"context"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

// All titles are invented for Bonnyread.

func profile(name string, atmos int) *evaluate.Compiled {
	single := func(id string, allowed bool) evaluate.Item {
		return evaluate.Item{Name: id, Qualities: []string{id}, Allowed: allowed}
	}
	p := evaluate.Profile{
		Name: name, Version: 1, UpgradeScoreIncrement: 1, UpgradesAllowed: true, UpgradeUntilScore: 1000,
		Items: []evaluate.Item{
			single("WEBDL-720p", true), single("WEBDL-1080p", true), single("Bluray-1080p", true), single("Remux-2160p", true),
		},
		Cutoff: "WEBDL-1080p", Scores: map[string]int{"Atmos": atmos},
	}
	formats := []customformat.Format{{Name: "Atmos", Conditions: []cond.Condition{{Name: "atmos", Type: cond.ReleaseTitle, Patterns: []string{`\bATMOS\b`}}}}}
	c, _, err := evaluate.Compile(arr.Engine{}, p, formats, nil)
	if err != nil {
		panic(err)
	}
	return c
}

func releases(titles ...string) []evaluate.Release {
	out := make([]evaluate.Release, len(titles))
	for i, title := range titles {
		out[i] = evaluate.Release{Title: title, Protocol: "usenet", Seeders: -1, Leechers: -1}
	}
	return out
}

func TestRunRanksAndCompares(t *testing.T) {
	ctx := context.Background()
	opt := evaluate.Options{Mode: evaluate.Interactive, Explain: true, Now: time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)}
	input := releases(
		"Lantern.Harbor.2024.720p.WEB-DL.DDP5.1.Atmos-GRP",
		"Lantern.Harbor.2024.1080p.WEB-DL.DDP5.1-GRP",
		"Lantern.Harbor.2024.480p.DVDRip.x264-GRP",
		"Other.Ferry.2023.1080p.BluRay.x264-GRP",
	)
	a, err := Run(ctx, arr.Engine{}, profile("Plain", 0), "movie", input, nil, opt)
	if err != nil {
		t.Fatal(err)
	}
	if a[3].Rank != 1 || a[1].Rank != 2 || a[0].Rank != 3 || a[2].Rank != 0 || a[2].Decision.Verdict != evaluate.Reject {
		t.Fatalf("ranks = %+v", a)
	}
	if a[0].LostTo != 3 || a[0].LostOn != "quality" || a[3].LostTo != -1 || a[0].CutoffPosition != CutoffBelow || a[1].CutoffPosition != CutoffAt ||
		a[3].CutoffPosition != CutoffAbove || a[2].CutoffPosition != CutoffUnlisted || a[2].QualityRank != -1 {
		t.Fatalf("rows = %+v", a)
	}
	// Each release is matched to the title it names.
	if !a[3].Decision.Matched {
		t.Fatalf("own identity not matched: %+v", a[3].Decision)
	}

	b, err := Run(ctx, arr.Engine{}, profile("Atmos", 500), "movie", input, nil, opt)
	if err != nil {
		t.Fatal(err)
	}
	moves := Compare(a, b)
	if b[0].Decision.Score != 500 {
		t.Fatalf("b score = %d", b[0].Decision.Score)
	}
	if delta, ok := moves[0].Delta(); !ok || delta != 0 {
		t.Fatalf("move = %+v", moves[0])
	}
	if _, ok := moves[2].Delta(); ok {
		t.Fatalf("rejected move = %+v", moves[2])
	}

	if _, err := Run(ctx, arr.Engine{}, profile("Plain", 0), "music", input, nil, opt); err == nil {
		t.Fatal("music domain accepted")
	}
}

func TestIdentityTV(t *testing.T) {
	episode := Identity(arr.Engine{}, "tv", "Night.Ferry.S02E05.1080p.WEB-DL-GRP")
	if episode.Episode == nil || episode.Episode.Season != 2 || episode.Episode.Episode != 5 {
		t.Fatalf("episode target = %+v", episode)
	}
	pack := Identity(arr.Engine{}, "tv", "Night.Ferry.S02.1080p.WEB-DL-GRP")
	if pack.Season == nil || pack.Season.Season != 2 || len(pack.Season.Episodes) != 1 {
		t.Fatalf("pack target = %+v", pack)
	}
	multi := Identity(arr.Engine{}, "tv", "Night.Ferry.S02E05E06.1080p.WEB-DL-GRP")
	if multi.Season == nil || len(multi.Season.Episodes) != 2 {
		t.Fatalf("multi target = %+v", multi)
	}
	c := profile("Plain", 0)
	rows, err := Run(context.Background(), arr.Engine{}, c, "tv", releases("Night.Ferry.S02E05.1080p.WEB-DL-GRP", "Night.Ferry.S02.720p.WEB-DL-GRP"), nil,
		evaluate.Options{Mode: evaluate.Interactive, Now: time.Now()})
	if err != nil || rows[0].Rank == 0 || rows[1].Rank == 0 {
		t.Fatalf("tv rows = %+v %v", rows, err)
	}
}
