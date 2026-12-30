package tv

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

func TestTVPayloadClaims(t *testing.T) {
	identity := tvPayloadIdentity{
		titles: map[string]bool{"harborsignal": true, "harborsignal2019": true, "cafedawn": true},
		season: 1, episode: 2, absolute: 14, airDate: "2021-01-10",
	}
	for want, names := range map[tvNameClaim][]string{
		tvNameConfirms: {
			"Harbor.Signal.S01E02.1080p.WEB-DL-GROUP", "harbor_signal s1e2 [720p]", "[Group] Harbor Signal - 1x02 - Pilot",
			"Harbor Signal (2019) - S01E02", "Café & Dawn S01E02", "Cafe.and.Dawn.S01E02", "Harbor.Signal.S01E02-720p", "Harbor.Signal.S01E02v2",
			"Harbor Signal S01E02 - 24 Hours", "Harbor Signal Season 1 Episode 2", "Harbor.Signal.S01E02.1920x1080",
			"Harbor.Signal.S01E02.2021.01.10",
		},
		tvNameContradicts: {
			"Mountain.Signal.S01E02", "Harbor.Signal.After.Dark.S01E02", "hs-s01e02", "Harbor.Signal.S02E02", "Harbor.Signal.S01E20",
			"Harbor.Signal.2x02", "Harbor.Signal.S01E02E03", "Harbor.Signal.S01E02-E03", "Harbor.Signal.S01E02-03.1080p",
			"Harbor.Signal.S01E02.S01E03", "Harbor.Signal.S01E02.1080p.S01E03", "Harbor.Signal.S01E02.S02E02", "Harbor.Signal.S01.1080p",
			"Harbor Signal Season 2 Episode 2", "Harbor Signal Episode 3", "E03", "S01E03", "Harbor.Signal.2021.01.11",
			"Harbor.Signal.S01E02.2021.01.11", "Harbor Signal - 03", "Harbor.Signal.S01E02.sample", "sample",
			"Harbor Signal Episode 2-3", "Harbor.Signal.E02+E03", "Harbor.Signal.Ep.2&3",
		},
		tvNameUnparseable: {
			"", "b7e2f9047c1d4a5e9f3056a8c2d1e0f4", "018f29b0-7a50-e123-aada-7a1bee152002", "xK3s9Qe4Lw", "S01E02", "Pilot",
			"Harbor Signal", "Harbor Signal - 02", "Harbor Signal 102", "Harbor Signal - 014", "Harbor.Signal.2019.1080p", "Harbor.Signal.2021.01.10",
		},
	} {
		for _, name := range names {
			if got := identity.claim(name); got != want {
				t.Errorf("claim(%q) = %d, want %d", name, got, want)
			}
		}
	}
}

func TestTVPayloadDailyClaims(t *testing.T) {
	const date = "2024-01-05"
	episode := acquisition.TVEpisode{Title: "Evening Ledger 2024", AirDate: date, Season: 2024, Episode: 6}
	dates := dailyDates{date: {
		{SeasonNumber: 2024, EpisodeNumber: 5},
		{SeasonNumber: 2024, EpisodeNumber: 6},
	}}
	for _, tt := range []struct {
		name  string
		match bool
		err   error
	}{
		{"Evening.Ledger.2024.2024.01.05.Part.2.1080p", true, nil},
		{"Evening Ledger 2024 2024 01 05 Part 1 1080p", false, errDailyMismatch},
		{"Evening.Ledger.2024.2024-01-05.Part.3.1080p", false, releaseparser.ErrMissingTVAirDatePart},
		{"Evening.Ledger.2024.20240105.1080p", false, ErrDailyAmbiguous},
		{"Evening.Ledger.2024.01.02.2027.1080p", false, releaseparser.ErrAmbiguousTVDate},
		{"Evening.Ledger.2024.2024.01.06.1080p", false, errDailyMismatch},
		{"Evening.Ledger.Extra.2024.2024.01.05.Part.2.1080p", false, errDailyMismatch},
		{"Evening.Ledger.2024.2024.01.05.2024.01.06.1080p", false, errDailyMismatch},
		{"Evening.Ledger.2024.2024.01.05-06.1080p", false, errDailyMismatch},
		{"Evening.Ledger.2024.2024.01.05.Part.2.sample", false, errDailyMismatch},
		{"Evening.Ledger.2024.2024.01.05.E05-E06", false, errDailyMismatch},
		{"Morning.Ledger.2024.2024.01.05.Part.2.1080p", false, errDailyMismatch},
	} {
		engine := arr.Engine{}
		parsed, err := resolveDailyEpisode(engine, tt.name, episode, dates)
		if err == nil && !matchesDailySeries(engine, tt.name, episode.Title, parsed.AirDate, nil, 0) {
			err = errDailyMismatch
		}
		if got := err == nil && parsed.AirDate != ""; got != tt.match || !errors.Is(err, tt.err) {
			t.Errorf("%q: matched=%v, error=%v; want %v, %v", tt.name, got, err, tt.match, tt.err)
		}
	}
}
