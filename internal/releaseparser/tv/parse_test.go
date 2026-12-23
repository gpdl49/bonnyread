package tv

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Titles are invented for Bonnyread; none is copied from an upstream corpus.
func TestParse(t *testing.T) {
	for _, test := range []struct {
		release  string
		title    string
		seasons  []int
		episodes []int
		absolute []int
		airDate  string
		part     int
		full     bool
		partial  bool
		special  bool
		subGroup string
		hash     string
	}{
		{release: "Harbor.Signal.S02E05.1080p.WEB-DL.x264-QUAY", title: "Harbor Signal", seasons: []int{2}, episodes: []int{5}},
		{release: "Harbor Signal 3x07 Lantern Night [HDTV-720p]", title: "Harbor Signal", seasons: []int{3}, episodes: []int{7}},
		{release: "Harbor.Signal.2019.S01E02.720p.HDTV.x264-QUAY", title: "Harbor Signal 2019", seasons: []int{1}, episodes: []int{2}},
		{release: "Harbor.Signal.S01E02E03.1080p.WEB-DL-QUAY", title: "Harbor Signal", seasons: []int{1}, episodes: []int{2, 3}},
		{release: "Harbor.Signal.S01E04-06.720p.HDTV-QUAY", title: "Harbor Signal", seasons: []int{1}, episodes: []int{4, 5, 6}},
		{release: "Harbor.Signal.S04.1080p.BluRay.x264-QUAY", title: "Harbor Signal", seasons: []int{4}, full: true},
		{release: "Harbor Signal Season 2 Complete 720p", title: "Harbor Signal", seasons: []int{2}, full: true},
		{release: "Harbor.Signal.S01-S03.1080p.BluRay-QUAY", title: "Harbor Signal", seasons: []int{1, 2, 3}, full: true},
		{release: "Harbor.Signal.S02.Part.1.720p.WEB-DL-QUAY", title: "Harbor Signal", seasons: []int{2}, partial: true},
		{release: "Harbor.Signal.S02.Special.Lantern.Night.720p.HDTV-QUAY", title: "Harbor Signal", seasons: []int{2}, special: true},
		{release: "Evening.Ledger.2021.03.14.720p.HDTV.x264-INK", title: "Evening Ledger", seasons: []int{0}, airDate: "2021-03-14"},
		{release: "Evening.Ledger.2021.03.14.Part.2.720p.HDTV-INK", title: "Evening Ledger", seasons: []int{0}, airDate: "2021-03-14", part: 2},
		{release: "Evening Ledger 14.03.2021 720p", title: "Evening Ledger", seasons: []int{0}, airDate: "2021-03-14"},
		{release: "[Tidepool] Kite Runners - 07 [1080p][0A1B2C3D].mkv", title: "Kite Runners", seasons: []int{0}, absolute: []int{7}, subGroup: "Tidepool", hash: "0A1B2C3D"},
		{release: "[Tidepool] Kite Runners - 101-103 [720p]", title: "Kite Runners", seasons: []int{0}, absolute: []int{101, 102, 103}, subGroup: "Tidepool"},
		{release: "[Tidepool] Kite Runners - 12.5 [720p]", title: "Kite Runners", seasons: []int{0}, special: true, subGroup: "Tidepool"},
		{release: "Paper.Lanterns.Part.2.720p.HDTV.x264-FOLD", title: "Paper Lanterns", seasons: []int{1}, episodes: []int{2}},
		{release: "Paper.Lanterns.Part.Three.720p.HDTV.x264-FOLD", title: "Paper Lanterns", seasons: []int{1}, episodes: []int{3}},
		{release: "Harbor.Signal.213.hdtv-quay", title: "Harbor Signal", seasons: []int{2}, episodes: []int{13}},
		{release: "S03E09 Lantern Night [SDTV]", seasons: []int{3}, episodes: []int{9}},
		{release: "Harbor Signal - [02x01] - Episode 1", title: "Harbor Signal", seasons: []int{2}, episodes: []int{1}},
	} {
		t.Run(test.release, func(t *testing.T) {
			got, err := Parse(test.release)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != test.title || !slices.Equal(got.Seasons, test.seasons) || !slices.Equal(got.Episodes, nonNilInts(test.episodes)) ||
				!slices.Equal(got.AbsoluteNumbers, nonNilInts(test.absolute)) || got.AirDate != test.airDate || got.AirDatePart != test.part ||
				got.FullSeason != test.full || got.PartialSeason != test.partial || got.Special != test.special ||
				got.SubGroup != test.subGroup || got.Hash != test.hash {
				t.Fatalf("Parse() = %+v", got)
			}
		})
	}
}

func nonNilInts(values []int) []int {
	if values == nil {
		return []int{}
	}
	return values
}

func TestParseRejects(t *testing.T) {
	for _, release := range []string{
		"",
		"----",
		"Season 2",
		"0123456789abcdef0123456789abcdef",
		"Harbor Signal 1080p WEB-DL",
		"Harbor Signal password yenc",
	} {
		if got, err := Parse(release); !errors.Is(err, ErrNotParsed) {
			t.Errorf("Parse(%q) = %+v, %v; want ErrNotParsed", release, got, err)
		}
	}
	if _, err := Parse(strings.Repeat("a", maxTitleBytes+1)); !errors.Is(err, ErrInvalidTitle) {
		t.Errorf("oversized title: %v", err)
	}
	if _, err := Parse("Harbor\xff.S01E01"); !errors.Is(err, ErrInvalidTitle) {
		t.Errorf("invalid UTF-8: %v", err)
	}
}

func TestParseRejectsAmbiguousAndFutureDates(t *testing.T) {
	defer func(saved func() time.Time) { now = saved }(now)
	now = func() time.Time { return time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC) }
	for _, release := range []string{
		"Evening Ledger 03.04.2021 720p", // Day and month are both twelve or less.
		"Evening.Ledger.2027.01.15.720p.HDTV-INK",
		"Evening.Ledger.2021.02.30.720p.HDTV-INK",
	} {
		if got, err := Parse(release); !errors.Is(err, ErrNotParsed) {
			t.Errorf("Parse(%q) = %+v, %v; want ErrNotParsed", release, got, err)
		}
	}
	if got, err := Parse("Evening.Ledger.2026.12.24.720p.HDTV-INK"); err != nil || got.AirDate != "2026-12-24" {
		t.Errorf("tomorrow's air date = %+v, %v", got, err)
	}
}

func TestPossibleSpecial(t *testing.T) {
	for release, want := range map[string]bool{
		"Harbor.Signal.S02E00.Lantern.Night.720p.HDTV-QUAY": true,
		"Harbor.Signal.S02E01.720p.HDTV-QUAY":               false,
		"Harbor.Signal.S02.Special.720p.HDTV-QUAY":          true,
	} {
		got, err := Parse(release)
		if err != nil || got.PossibleSpecial() != want {
			t.Errorf("%s: PossibleSpecial() = %t (%+v, %v), want %t", release, got.PossibleSpecial(), got, err, want)
		}
	}
}

func FuzzTVParse(f *testing.F) {
	for _, seed := range []string{
		"Harbor.Signal.S02E05.1080p.WEB-DL.x264-QUAY",
		"[Tidepool] Kite Runners - 07 [1080p][0A1B2C3D].mkv",
		"Evening.Ledger.2021.03.14.Part.2.720p.HDTV-INK",
		"Harbor.Signal.S01-S03.1080p.BluRay-QUAY",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, release string) {
		got, err := Parse(release)
		if err != nil {
			if !errors.Is(err, ErrNotParsed) && !errors.Is(err, ErrInvalidTitle) && !errors.Is(err, ErrMatchTimeout) {
				t.Fatalf("unexpected error %v", err)
			}
			return
		}
		if !slices.IsSorted(got.Seasons) || !slices.IsSorted(got.Episodes) || !slices.IsSorted(got.AbsoluteNumbers) {
			t.Fatalf("unsorted numbering %+v", got)
		}
		if _, err := ParseAttributes(release); err != nil && !errors.Is(err, ErrMatchTimeout) {
			t.Fatal(err)
		}
		if _, err := ParseLanguages(release); err != nil && !errors.Is(err, ErrMatchTimeout) {
			t.Fatal(err)
		}
	})
}

func BenchmarkParse(b *testing.B) {
	for range b.N {
		_, _ = Parse("[Tidepool] Kite Runners - 07 [1080p][0A1B2C3D].mkv")
		_, _ = Parse("Harbor.Signal.S02E05.1080p.WEB-DL.x264-QUAY")
	}
}
