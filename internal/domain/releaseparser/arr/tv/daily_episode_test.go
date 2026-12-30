package tv

import (
	"errors"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"testing"
)

func TestMatchDailyEpisode(t *testing.T) {
	const title = "Evening Ledger"
	prior := now
	now = func() time.Time { return time.Date(2027, 1, 8, 0, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = prior })
	for _, test := range []struct {
		name, release, airDate string
		want                   bool
	}{
		{name: "dotted local date", release: "Evening.Ledger.2026.12.20.1080p.WEB-DL-GROUP", airDate: "2026-12-20", want: true},
		{name: "dashed date", release: "Evening Ledger 2026-12-20 720p", airDate: "2026-12-20", want: true},
		{name: "underscore and case", release: "evening_ledger_2026_12_20", airDate: "2026-12-20", want: true},
		{name: "episode title after date", release: "Evening.Ledger.2026.12.20.Guest.Night.1080p", airDate: "2026-12-20", want: true},
		// An airing at 23:30 New York time on 2026-12-20 is 04:30 UTC on the
		// 21st. Scene names carry the local date, so the UTC date is wrong.
		{name: "UTC date of a late airing", release: "Evening.Ledger.2026.12.21.1080p", airDate: "2026-12-20"},
		{name: "previous day", release: "Evening.Ledger.2026.12.19.1080p", airDate: "2026-12-20"},
		{name: "wrong series", release: "Morning.Ledger.2026.12.20.1080p", airDate: "2026-12-20"},
		{name: "title prefix collision", release: "Evening.Ledger.Extra.2026.12.20.1080p", airDate: "2026-12-20"},
		{name: "attached title", release: "Evening.Ledger2026.12.20.1080p", airDate: "2026-12-20"},
		{name: "mixed separators", release: "Evening.Ledger.2026-12.20.1080p", airDate: "2026-12-20", want: true},
		{name: "day first", release: "Evening.Ledger.20.12.2026.1080p", airDate: "2026-12-20", want: true},
		{name: "impossible date", release: "Evening.Ledger.2026.02.30.1080p", airDate: "2026-02-30"},
		{name: "second date", release: "Evening.Ledger.2026.12.20.2026.12.21.1080p", airDate: "2026-12-20"},
		{name: "date range", release: "Evening.Ledger.2026.12.20-21.1080p", airDate: "2026-12-20"},
		{name: "attached digits", release: "Evening.Ledger.2026.12.201.1080p", airDate: "2026-12-20"},
		{name: "part", release: "Evening.Ledger.2026.12.20.Part.2.1080p", airDate: "2026-12-20", want: true},
		{name: "compact date", release: "Evening.Ledger.20270105.1080p", airDate: "2027-01-05", want: true},
		{name: "six digit date", release: "Evening.Ledger.270105.1080p", airDate: "2027-01-05", want: true},
		{name: "spaces", release: "Evening Ledger 2027 01 05 1080p", airDate: "2027-01-05", want: true},
		{name: "named month", release: "Evening.Ledger.5th.Jan.2027.1080p", airDate: "2027-01-05", want: true},
		{name: "ambiguous", release: "Evening.Ledger.01.02.2027.1080p", airDate: "2027-01-02"},
		{name: "short part", release: "Evening.Ledger.2026.12.20.pt2.1080p", airDate: "2026-12-20"},
		{name: "standard coordinate too", release: "Evening.Ledger.S2026E101.2026.12.20.1080p", airDate: "2026-12-20"},
		{name: "standard coordinate after", release: "Evening.Ledger.2026.12.20.S01E02.1080p", airDate: "2026-12-20"},
		{name: "episode suffix", release: "Evening.Ledger.2026.12.20.E05.1080p", airDate: "2026-12-20"},
		{name: "pack", release: "Evening.Ledger.2026.12.20.COMPLETE.1080p", airDate: "2026-12-20"},
		{name: "sample", release: "Evening.Ledger.2026.12.20.sample", airDate: "2026-12-20"},
		{name: "unknown air date", release: "Evening.Ledger.2026.12.20.1080p", airDate: ""},
		{name: "invalid UTF-8", release: "Evening.Ledger.2026.12.20.\xff", airDate: "2026-12-20"},
		{name: "oversized", release: "Evening.Ledger.2026.12.20." + strings.Repeat("p", maxTitleBytes), airDate: "2026-12-20"},
	} {
		t.Run(test.name, func(t *testing.T) {
			offset, got := MatchDailyEpisode(test.release, title, test.airDate)
			if got != test.want {
				t.Fatalf("MatchDailyEpisode() = %t, want %t", got, test.want)
			}
			if got && offset != len("Evening.Ledger.") {
				t.Fatalf("offset %d does not start the date in %q", offset, test.release)
			}
		})
	}
}

// The standard matcher keeps refusing daily names, so a daily release can never
// fill a standard episode slot by its numbers.
func TestDailyNamesStayOutOfStandardMatching(t *testing.T) {
	if MatchesSingleEpisode("Evening.Ledger.2026.12.20.1080p", "Evening Ledger", 2026, 1220) {
		t.Fatal("a daily name matched a standard coordinate")
	}
}

func TestAmbiguousDailyDate(t *testing.T) {
	if _, err := Parse("Evening.Ledger.01.02.2027.1080p"); !errors.Is(err, releaseparser.ErrAmbiguousTVDate) {
		t.Fatalf("ambiguous date: %v", err)
	}
}

func TestDailyTitleEndingInYear(t *testing.T) {
	for _, name := range []string{
		"Election.Ledger.2024.2024-01-05.1080p.WEB-DL",
		"Election Ledger (2024) - 2024-01-05 20-00-00.mkv",
	} {
		for _, title := range []string{"Election Ledger", "Election Ledger 2024"} {
			if _, ok := MatchDailyEpisode(name, title, "2024-01-05", 2024); !ok {
				t.Fatalf("%q did not match %q", name, title)
			}
		}
	}
}
