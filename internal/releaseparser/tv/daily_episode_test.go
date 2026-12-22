package tv

import (
	"strings"
	"testing"
)

func TestMatchDailyEpisode(t *testing.T) {
	const title = "Evening Ledger"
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
		{name: "mixed separators", release: "Evening.Ledger.2026-12.20.1080p", airDate: "2026-12-20"},
		{name: "day first", release: "Evening.Ledger.20.12.2026.1080p", airDate: "2026-12-20"},
		{name: "impossible date", release: "Evening.Ledger.2026.02.30.1080p", airDate: "2026-02-30"},
		{name: "second date", release: "Evening.Ledger.2026.12.20.2026.12.21.1080p", airDate: "2026-12-20"},
		{name: "date range", release: "Evening.Ledger.2026.12.20-21.1080p", airDate: "2026-12-20"},
		{name: "attached digits", release: "Evening.Ledger.2026.12.201.1080p", airDate: "2026-12-20"},
		{name: "part", release: "Evening.Ledger.2026.12.20.Part.2.1080p", airDate: "2026-12-20"},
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
			if got && !strings.HasPrefix(test.release[offset:], "2026") {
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
