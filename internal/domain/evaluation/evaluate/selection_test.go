package evaluate

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

func singleTarget(number int) Target {
	return Target{Monitored: true, Episode: &EpisodeTarget{SeriesTitle: "Harbor Signal", Season: 1, Episode: number}}
}

func selectionRow(t *testing.T, rows []TVSelection, id string) TVSelection {
	t.Helper()
	for _, row := range rows {
		if row.Decision.Key.ReleaseID == id {
			return row
		}
	}
	t.Fatalf("no selection row for %q", id)
	return TVSelection{}
}

func requireSelectionFinding(t *testing.T, d Decision, code Code, params map[string]any) {
	t.Helper()
	for _, f := range d.Findings {
		if f.Code == code && f.Stage == StageSelection && f.Outcome == Defer && reflect.DeepEqual(f.Params, params) {
			return
		}
	}
	t.Fatalf("expected %s with %v, got %+v", code, params, d.Findings)
}

func TestTVSelectionUsesEvaluatedCoverage(t *testing.T) {
	c := compile(t, hdProfile())
	opt := Options{Mode: RSS}
	pack := evaluate(t, c, release("pack", "Harbor.Signal.S01.1080p.BluRay.x264-Group"), season(), opt)
	multi := evaluate(t, c, release("multi", "Harbor.Signal.S01E02E03.1080p.WEB-DL.x264-Group"), season(), opt)
	single := evaluate(t, c, release("single", "Harbor.Signal.S01E02.1080p.Remux.AVC-Group"), singleTarget(2), opt)
	if !slices.Equal(single.Gain, []int{2}) {
		t.Fatalf("single episode decision = %+v", single)
	}
	if comparison, _ := rank.Compare(single.Key, pack.Key, rank.TVKeys); comparison <= 0 {
		t.Fatal("the single must out-rank the pack")
	}
	rows := SelectTV([]Decision{single, multi, pack}, nil, 0)
	if row := selectionRow(t, rows, "pack"); !row.Selected || row.Fallback || row.Decision.Verdict != Accept {
		t.Fatalf("pack = %+v", row)
	}
	for _, d := range []Decision{single, multi} {
		row := selectionRow(t, rows, d.Key.ReleaseID)
		if row.Selected || !row.Fallback || row.Decision.Verdict != Accept {
			t.Fatalf("unselected decision = %+v", row)
		}
		requireSelectionFinding(t, row.Decision, SupersededBy, map[string]any{
			"release_ids": []string{"pack"}, "coverage_self": len(d.Gain),
			"coverage_winner": 3, "first_differing_key": rank.Coverage,
		})
	}

	// A pack with a partial gain still conflicts across its entire payload.
	profile := hdProfile()
	profile.Cutoff = "Remux-1080p"
	c = compile(t, profile)
	incumbents := []Incumbent{holder("e2", "Bluray-1080p")}
	partial := evaluate(t, c, release("partial", "Harbor.Signal.S01.1080p.BluRay.x264-Group"), season(func(s *SeasonTarget) {
		s.Pack.Kind = PackAny
		s.Episodes[1].Incumbents = incumbents
	}), opt)
	singleWithHolder := singleTarget(2)
	singleWithHolder.Incumbents = incumbents
	single = evaluate(t, c, release("single", "Harbor.Signal.S01E02.1080p.Remux.AVC-Group"), singleWithHolder, opt)
	if partial.Verdict != Accept || !slices.Equal(partial.Gain, []int{1, 3}) || single.Verdict != Accept {
		t.Fatalf("partial=%+v single=%+v", partial, single)
	}
	rows = SelectTV([]Decision{single, partial}, nil, 0)
	if !selectionRow(t, rows, "partial").Selected || selectionRow(t, rows, "single").Selected {
		t.Fatalf("partial payload collision: %+v", rows)
	}
}

func TestTVSelectionDeferredHoldAndDominance(t *testing.T) {
	c := compile(t, hdProfile())
	packRelease := release("pack", "Harbor.Signal.S01.1080p.BluRay.x264-Group")
	pack := timing(t, c, packRelease, season(), &DelayPolicy{UsenetDelay: time.Hour}, now, RSS)
	copyRelease := packRelease
	copyRelease.ID, copyRelease.IndexerID, copyRelease.IndexerPriority = "copy", "another-indexer", packRelease.IndexerPriority+1
	copy := evaluate(t, c, copyRelease, season(), Options{Mode: RSS})
	single := evaluate(t, c, release("single", "Harbor.Signal.S01E01.1080p.Remux.AVC-Group"), singleTarget(1), Options{Mode: RSS})
	batch := []Decision{single, copy}
	rows := SelectTV(batch, []Decision{pack}, 0)
	pending := selectionRow(t, rows, "pack")
	if !pending.Selected || pending.Fallback || pending.Decision.Verdict != Deferred || !pending.Decision.Until.Equal(now.Add(time.Hour)) {
		t.Fatalf("pending pack = %+v", pending)
	}
	for _, id := range []string{"single", "copy"} {
		row := selectionRow(t, rows, id)
		if row.Selected || !row.Fallback {
			t.Fatalf("expected a fallback hold, got %+v", row)
		}
		requireSelectionFinding(t, row.Decision, HeldBy, map[string]any{"release_ids": []string{"pack"}})
	}
	requireSelectionFinding(t, selectionRow(t, rows, "copy").Decision, DominatedBy, map[string]any{
		"release_ids": []string{"pack"}, "first_differing_key": rank.IndexerPriority,
		"coverage_self": 3, "coverage_winner": 3,
	})
	slices.Reverse(batch)
	if reversed := SelectTV(batch, []Decision{pack}, 0); !reflect.DeepEqual(rows, reversed) {
		t.Fatalf("input reorder changed selection: %+v vs %+v", rows, reversed)
	}

	// When that pending release is rejected on re-evaluation, its prior
	// deferral no longer reserves the payload, even for a match rejection.
	rejectedRelease := packRelease
	rejectedRelease.Title = "Unrelated.Show.S01.1080p.BluRay.x264-Group"
	rejected := evaluate(t, c, rejectedRelease, season(), Options{Mode: RSS})
	rows = SelectTV(append(batch, rejected), []Decision{pack}, 0)
	if len(rows) != 2 || !selectionRow(t, rows, "copy").Selected {
		t.Fatalf("a freshly rejected hold affected selection: %+v", rows)
	}
}

func TestTVSelectionFallbackIsCounted(t *testing.T) {
	value := func() float64 {
		t.Helper()
		families, err := metrics.Default.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range families {
			if f.GetName() == "bonnyread_evaluation_selection_fallback_total" {
				return f.Metric[0].GetCounter().GetValue()
			}
		}
		t.Fatal("selection fallback metric missing")
		return 0
	}
	before := value()
	c := compile(t, hdProfile())
	one := evaluate(t, c, release("single", "Harbor.Signal.S01E01.1080p.WEB-DL.x264-Group"), singleTarget(1), Options{})
	pack := evaluate(t, c, release("pack", "Harbor.Signal.S01.1080p.BluRay.x264-Group"), season(), Options{})
	rows := SelectTV([]Decision{one, pack}, nil, 1)
	if len(rows) != 2 || !rows[0].Decision.SelectionFallback || !rows[1].Decision.SelectionFallback || value() != before+1 {
		t.Fatalf("expected one counted fallback: %+v, counter %v → %v", rows, before, value())
	}
}

func TestTVRankCoverageAndOptionalFlags(t *testing.T) {
	c := compile(t, hdProfile())
	one := release("single", "Harbor.Signal.S01E02.1080p.BluRay.x264-Group")
	two := release("multi", "Harbor.Signal.S01E01E02.1080p.BluRay.x264-Group")
	full := release("pack", "Harbor.Signal.S01.1080p.BluRay.x264-Group")
	compare := func(a, b Decision, first rank.Name) {
		t.Helper()
		if result, key := rank.Compare(a.Key, b.Key, rank.TVKeys); result <= 0 || key != first {
			t.Fatalf("rank of %s vs %s = %d %q, want >0 by %s", a.Key.ReleaseID, b.Key.ReleaseID, result, key, first)
		}
	}
	for _, anime := range []bool{false, true} {
		opt := Options{Anime: anime}
		s := evaluate(t, c, one, singleTarget(2), opt)
		m := evaluate(t, c, two, season(), opt)
		p := evaluate(t, c, full, season(), opt)
		compare(p, m, rank.Coverage)
		if anime {
			compare(m, s, rank.Coverage)
		} else {
			compare(s, m, rank.Coverage)
		}
	}
	earlier := release("earlier", "Harbor.Signal.S01E01.1080p.BluRay.x264-Group")
	earlier.IndexerPriority = one.IndexerPriority + 100
	compare(evaluate(t, c, earlier, singleTarget(1), Options{}), evaluate(t, c, one, singleTarget(2), Options{}), rank.FirstItem)
	flagged := one
	flagged.ID = "flagged"
	flagged.IndexerFlags = cond.Is(cond.IndexerFlags{Set: []string{"PTP_Golden", "golden", "scene"}, DownloadFactor: 0.5, UploadFactor: 2})
	opt := Options{PreferIndexerFlags: true}
	a := evaluate(t, c, flagged, singleTarget(2), opt)
	compare(a, evaluate(t, c, one, singleTarget(2), opt), rank.IndexerFlags)
	if a.Key.IndexerFlagScore != 5 || evaluate(t, c, flagged, singleTarget(2), Options{}).Key.IndexerFlagScore != 0 {
		t.Fatalf("unexpected optional flag score: %+v", a.Key)
	}
}

func TestTVSelectionExplainsWinningCombination(t *testing.T) {
	c := compile(t, hdProfile())
	pack := evaluate(t, c, release("pack", "Harbor.Signal.S01.1080p.WEB-DL.x264-Group"), season(), Options{})
	multi := evaluate(t, c, release("a-multi", "Harbor.Signal.S01E02E03.1080p.BluRay.x264-Group"), season(), Options{})
	single := evaluate(t, c, release("z-single", "Harbor.Signal.S01E01.1080p.Remux.AVC-Group"), singleTarget(1), Options{})
	rows := SelectTV([]Decision{single, pack, multi}, nil, 0)
	if !selectionRow(t, rows, "z-single").Selected || !selectionRow(t, rows, "a-multi").Selected {
		t.Fatalf("expected the higher-ranked combination, got %+v", rows)
	}
	requireSelectionFinding(t, selectionRow(t, rows, "pack").Decision, SupersededBy, map[string]any{
		"release_ids": []string{"a-multi", "z-single"}, "coverage_self": 3, "coverage_winner": 3, "first_differing_key": rank.Quality,
	})
}
