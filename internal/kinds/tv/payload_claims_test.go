package tv

import "testing"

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

// TestTVPayloadDailyClaims checks a daily episode that aired at 23:30 New
// York time on 2026-12-20, which is 04:30 UTC on 2026-12-21. Only the local
// date names it.
func TestTVPayloadDailyClaims(t *testing.T) {
	identity := tvPayloadIdentity{
		titles: map[string]bool{"eveningledger": true, "theeveningledger": true},
		season: 2026, episode: 140, airDate: "2026-12-20", daily: true,
	}
	for want, names := range map[tvNameClaim][]string{
		tvNameConfirms: {
			"Evening.Ledger.2026.12.20.1080p.WEB-DL-GROUP", "evening ledger 2026-12-20 [720p]", "The.Evening.Ledger.2026.12.20",
			"Evening.Ledger.2026.12.20.Guest.Night.1080p", "Evening.Ledger.S2026E140.2026.12.20",
			"Evening Ledger - 2026-12-20 - 12 Angry Guests",
		},
		tvNameContradicts: {
			"Evening.Ledger.2026.12.21.1080p", "Evening.Ledger.2026.12.19", "Evening.Ledger.Weekend.2026.12.20",
			"Morning.Ledger.2026.12.20", "Evening.Ledger.2026.12.20.2026.12.21", "Evening.Ledger.2026.12.20.Part.2",
			"Evening.Ledger.2026.12.20.pt1", "Evening.Ledger.S2026E141.2026.12.20", "Evening.Ledger.2026.12.20.sample",
			// Day and episode ranges name more than this episode.
			"Evening.Ledger.2026.12.20-21.1080p", "Evening.Ledger.2026.12.20+21", "Evening.Ledger.2026.12.20.to.21",
			"Evening Ledger 2026-12-20 and 21", "Evening.Ledger.2026.12.20.Ep.140-141", "Evening.Ledger.2026.12.20.E140&E141",
			// The date names the episode, so another series is a contradiction
			// even when a season or episode marker agrees.
			"Morning.Ledger.2026.12.20.E140", "Morning.Ledger.E140.2026.12.20", "Morning Ledger 2026-12-20 Episode 140",
			"Morning.Ledger.S2026E140.2026.12.20",
		},
		tvNameUnparseable: {"", "2026.12.20.1080p", "b7e2f9047c1d4a5e9f3056a8c2d1e0f4", "Guest Night", "Evening.Ledger.2026.12.20.E140"},
	} {
		for _, name := range names {
			if got := identity.claim(name); got != want {
				t.Errorf("claim(%q) = %d, want %d", name, got, want)
			}
		}
	}
	// A standard series keeps treating a bare matching date as unparseable.
	identity.daily = false
	if got := identity.claim("Evening.Ledger.2026.12.20.1080p"); got != tvNameUnparseable {
		t.Errorf("standard claim of a date = %d", got)
	}
}
