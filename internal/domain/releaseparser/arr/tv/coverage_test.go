package tv

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMatchCoverage(t *testing.T) {
	const title = "Harbor Signal"
	for _, test := range []struct {
		name     string
		release  string
		season   int
		episodes []int
		full     bool
		offset   int
	}{
		{name: "attached pair", release: "Harbor.Signal.S01E02E03.1080p.WEB-DL-GROUP", season: 1, episodes: []int{2, 3}, offset: 14},
		{name: "attached triple", release: "harbor_signal s1e1e2e3 [720p]", season: 1, episodes: []int{1, 2, 3}, offset: 14},
		{name: "range with marker", release: "Harbor.Signal.S03E07-E09.1080p", season: 3, episodes: []int{7, 8, 9}, offset: 14},
		{name: "range without marker", release: "Harbor.Signal.S03E07-09.1080p", season: 3, episodes: []int{7, 8, 9}, offset: 14},
		{name: "range at end", release: "Harbor Signal S03E07-E08", season: 3, episodes: []int{7, 8}, offset: 14},
		{name: "season pack", release: "Harbor.Signal.S02.1080p.BluRay.x264-GROUP", season: 2, full: true, offset: 14},
		{name: "season pack at end", release: "Harbor.Signal.S2", season: 2, full: true, offset: 14},
		{name: "season word", release: "Harbor.Signal.Season.2.1080p.WEB-DL", season: 2, full: true, offset: 14},
		{name: "season word attached", release: "Harbor Signal Season02 [1080p]", season: 2, full: true, offset: 14},
		{name: "complete marker", release: "Harbor.Signal.S02.COMPLETE.1080p.WEB-DL", season: 2, full: true, offset: 14},
		{name: "complete marker only", release: "Harbor.Signal.S02.Complete", season: 2, full: true, offset: 14},
		{name: "canonically equivalent accents", release: "Cafe\u0301.Signal.S04.2160p", season: 4, full: true, offset: 14},
	} {
		t.Run(test.name, func(t *testing.T) {
			seriesTitle := title
			if strings.HasPrefix(test.release, "Cafe") {
				seriesTitle = "Café Signal"
			}
			got, offset, ok := MatchCoverage(test.release, seriesTitle)
			if !ok || got.Season != test.season || got.FullSeason != test.full || !slices.Equal(got.Episodes, test.episodes) || offset != test.offset {
				t.Fatalf("MatchCoverage() = %+v, %d, %t; want season %d episodes %v full %t offset %d",
					got, offset, ok, test.season, test.episodes, test.full, test.offset)
			}
		})
	}

	for _, test := range []struct{ name, release string }{
		{name: "single episode", release: "Harbor.Signal.S01E02.1080p"},
		{name: "wrong title", release: "Mountain.Signal.S01E02E03.1080p"},
		{name: "title prefix collision", release: "Harbor.Signal.After.Dark.S01.1080p"},
		{name: "attached title marker", release: "Harbor.SignalS01.1080p"},
		{name: "attached resolution", release: "Harbor.Signal.S011080p"},
		{name: "attached suffix", release: "Harbor.Signal.S01E02E03web"},
		{name: "gap in list", release: "Harbor.Signal.S01E02E04.1080p"},
		{name: "descending list", release: "Harbor.Signal.S01E03E02.1080p"},
		{name: "repeated episode", release: "Harbor.Signal.S01E02E02.1080p"},
		{name: "descending range", release: "Harbor.Signal.S01E05-E03.1080p"},
		{name: "empty range", release: "Harbor.Signal.S01E05-E05.1080p"},
		{name: "list then range", release: "Harbor.Signal.S01E01E02-E04.1080p"},
		{name: "range then list", release: "Harbor.Signal.S01E01-E02E03.1080p"},
		{name: "two ranges", release: "Harbor.Signal.S01E01-E02-E03.1080p"},
		{name: "spaced episode", release: "Harbor.Signal.S01E01.E02.1080p"},
		{name: "versioned range", release: "Harbor.Signal.S01E02-03v2.1080p"},
		{name: "episode zero", release: "Harbor.Signal.S01E00E01.1080p"},
		{name: "special season pack", release: "Harbor.Signal.S00.1080p"},
		{name: "special multi-episode", release: "Harbor.Signal.S00E01E02.1080p"},
		{name: "multi-season range", release: "Harbor.Signal.S01-S03.1080p"},
		{name: "multi-season short range", release: "Harbor.Signal.S01-03.1080p"},
		{name: "multi-season attached", release: "Harbor.Signal.S01S02.1080p"},
		{name: "multi-season words", release: "Harbor.Signal.Season.1-3.1080p"},
		{name: "two seasons", release: "Harbor.Signal.S01.S02.1080p"},
		{name: "two coordinates", release: "Harbor.Signal.S01E01E02.S01E03E04.1080p"},
		{name: "pack and episode", release: "Harbor.Signal.S01.E02.1080p"},
		{name: "partial season", release: "Harbor.Signal.S01.Part.1.1080p"},
		{name: "partial season short", release: "Harbor.Signal.S01.Pt2.1080p"},
		{name: "volume", release: "Harbor.Signal.S01.Vol.2.1080p"},
		{name: "disc", release: "Harbor.Signal.S01.D1.1080p.BluRay"},
		{name: "extras", release: "Harbor.Signal.S01.Extras.1080p"},
		{name: "specials", release: "Harbor.Signal.S01.Specials.1080p"},
		{name: "sample", release: "Harbor.Signal.S01.1080p.SAMPLE"},
		{name: "batch", release: "Harbor.Signal.S01E01E02.BATCH.1080p"},
		{name: "range after quality", release: "Harbor.Signal.S01.1080p.03-05"},
		{name: "daily", release: "Harbor.Signal.S01.2026.12.20.1080p"},
		{name: "invalid UTF-8", release: "Harbor.Signal.S01.\xff"},
		{name: "path", release: "Harbor.Signal/S01.1080p"},
		{name: "oversized", release: "Harbor.Signal.S01." + strings.Repeat("p", maxTitleBytes)},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, _, ok := MatchCoverage(test.release, title); ok {
				t.Fatalf("MatchCoverage(%q) = %+v, want no match", test.release, got)
			}
		})
	}
}

// Coverage and single-episode matching never both accept a name.
func TestCoverageExcludesSingleEpisode(t *testing.T) {
	for _, release := range []string{
		"Harbor.Signal.S01E02.1080p", "Harbor.Signal.S01E02E03.1080p",
		"Harbor.Signal.S01E02-E03.1080p", "Harbor.Signal.S01.1080p",
	} {
		_, _, coverage := MatchCoverage(release, "Harbor Signal")
		single := MatchesSingleEpisode(release, "Harbor Signal", 1, 2)
		if coverage == single {
			t.Fatalf("%q: coverage %t, single %t", release, coverage, single)
		}
	}
}

// The synthetic corpus cases that name several standard episodes or a full
// season parse to the asserted structure; the others are not coverage.
func TestMatchCoverageSyntheticCorpus(t *testing.T) {
	data, err := os.ReadFile("../../../../../testdata/release-parser/tv.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Cases []struct {
			ID        string `json:"id"`
			Title     string `json:"title"`
			Structure struct {
				Title       string `json:"title"`
				Seasons     []int  `json:"seasons"`
				Episodes    []int  `json:"episodes"`
				FullSeason  bool   `json:"full_season"`
				MultiSeason bool   `json:"multi_season"`
			} `json:"structure"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatal(err)
	}
	covered := 0
	for _, test := range corpus.Cases {
		s := test.Structure
		if s.Title == "" {
			continue
		}
		want := len(s.Seasons) == 1 && s.Seasons[0] > 0 && !s.MultiSeason && (s.FullSeason || len(s.Episodes) > 1)
		got, _, ok := MatchCoverage(test.Title, s.Title)
		if ok != want {
			t.Errorf("%s: MatchCoverage ok = %t, want %t", test.ID, ok, want)
			continue
		}
		if !want {
			continue
		}
		covered++
		var episodes []int
		if !s.FullSeason {
			episodes = s.Episodes
		}
		if got.Season != s.Seasons[0] || got.FullSeason != s.FullSeason || !slices.Equal(got.Episodes, episodes) {
			t.Errorf("%s: MatchCoverage = %+v, want %+v", test.ID, got, s)
		}
	}
	if covered < 6 {
		t.Fatalf("only %d synthetic coverage cases", covered)
	}
}

// FuzzMatchCoverage checks the invariants of an accepted coverage and that
// a name is never both coverage and a single episode.
func FuzzMatchCoverage(f *testing.F) {
	for _, seed := range []string{
		"Harbor.Signal.S01E02E03.1080p", "Harbor.Signal.S01E02-E05", "Harbor.Signal.S01.COMPLETE",
		"Harbor.Signal.Season 2 [720p]", "Harbor.Signal.S01E02", "Harbor.Signal.S01-S02",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, release string) {
		got, offset, ok := MatchCoverage(release, "Harbor Signal")
		if !ok {
			return
		}
		if got.Season <= 0 || offset <= 0 || offset >= len(release) || got.FullSeason != (got.Episodes == nil) {
			t.Fatalf("%q: invalid coverage %+v at %d", release, got, offset)
		}
		for i, n := range got.Episodes {
			if n <= 0 || i > 0 && n != got.Episodes[i-1]+1 {
				t.Fatalf("%q: episodes %v", release, got.Episodes)
			}
		}
		if len(got.Episodes) == 1 {
			t.Fatalf("%q: single episode coverage", release)
		}
		for _, n := range append(got.Episodes, 1) {
			if MatchesSingleEpisode(release, "Harbor Signal", got.Season, n) {
				t.Fatalf("%q is also single episode %d", release, n)
			}
		}
	})
}
