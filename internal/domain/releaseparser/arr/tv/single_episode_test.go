package tv

import (
	"strings"
	"testing"
)

func TestMatchesSingleEpisode(t *testing.T) {
	const title = "Harbor Signal"
	for _, test := range []struct {
		name        string
		release     string
		seriesTitle string
		season, ep  int
		want        bool
	}{
		{name: "dotted release", release: "Harbor.Signal.S01E02.1080p.WEB-DL-GROUP", seriesTitle: title, season: 1, ep: 2, want: true},
		{name: "whitespace and case", release: "harbor_signal s1e2 [720p]", seriesTitle: title, season: 1, ep: 2, want: true},
		{name: "only the episode marker", release: "Harbor Signal S01E02", seriesTitle: title, season: 1, ep: 2, want: true},
		{name: "canonically equivalent accents", release: "Cafe\u0301.Signal.S12E145.2160p", seriesTitle: "Café Signal", season: 12, ep: 145, want: true},
		{name: "wrong title", release: "Mountain.Signal.S01E02.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "title prefix collision", release: "Harbor.Signal.After.Dark.S01E02", seriesTitle: title, season: 1, ep: 2},
		{name: "alternate titles out of scope", release: "Harbour.Signal.S01E02", seriesTitle: title, season: 1, ep: 2},
		{name: "wrong season", release: "Harbor.Signal.S02E02", seriesTitle: title, season: 1, ep: 2},
		{name: "wrong episode", release: "Harbor.Signal.S01E20", seriesTitle: title, season: 1, ep: 2},
		{name: "attached title marker", release: "Harbor.SignalS01E02.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "attached resolution", release: "Harbor.Signal.S01E021080p", seriesTitle: title, season: 1, ep: 2},
		{name: "unclear suffix boundary", release: "Harbor.Signal.S01E02web", seriesTitle: title, season: 1, ep: 2},
		{name: "attached episode continuation", release: "Harbor.Signal.S01E02E03.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "range", release: "Harbor.Signal.S01E02-03.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "second marker", release: "Harbor.Signal.S01E02.S01E03.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "separate episode", release: "Harbor.Signal.S01E02-E03.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "versioned continuation", release: "Harbor.Signal.S01E02-03v2.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "wide-number continuation", release: "Harbor.Signal.S01E02-０３.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "range after quality", release: "Harbor.Signal.S01E02.1080p.03-05", seriesTitle: title, season: 1, ep: 2},
		{name: "pack keyword", release: "Harbor.Signal.S01E02.1080p.COMPLETE", seriesTitle: title, season: 1, ep: 2},
		{name: "season pack", release: "Harbor.Signal.S01.1080p.COMPLETE", seriesTitle: title, season: 1, ep: 2},
		{name: "daily", release: "Harbor.Signal.2026.12.20.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "absolute", release: "Harbor.Signal.002.1080p", seriesTitle: title, season: 1, ep: 2},
		{name: "special", release: "Harbor.Signal.S00E02.1080p", seriesTitle: title, season: 0, ep: 2, want: true},
		{name: "sample", release: "Harbor.Signal.S01E02.1080p.SAMPLE", seriesTitle: title, season: 1, ep: 2},
		{name: "invalid UTF-8", release: "Harbor.Signal.S01E02.\xff", seriesTitle: title, season: 1, ep: 2},
		{name: "oversized", release: "Harbor.Signal.S01E02." + strings.Repeat("p", maxTitleBytes), seriesTitle: title, season: 1, ep: 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := MatchesSingleEpisode(test.release, test.seriesTitle, test.season, test.ep); got != test.want {
				t.Fatalf("MatchesSingleEpisode() = %t, want %t", got, test.want)
			}
		})
	}
}
