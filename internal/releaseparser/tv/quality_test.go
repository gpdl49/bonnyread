package tv

import (
	"slices"
	"testing"
)

// Titles are invented for Bonnyread.
func TestParseAttributes(t *testing.T) {
	for _, test := range []struct {
		release string
		want    Quality
		group   string
		version int
		repack  bool
	}{
		{"Harbor.Signal.S02E05.1080p.WEB-DL.x264-QUAY", Quality{"webdl", 1080, "none"}, "QUAY", 1, false},
		{"Harbor.Signal.S02E05.720p.HDTV.x264-QUAY", Quality{"hdtv", 720, "none"}, "QUAY", 1, false},
		{"Harbor.Signal.S02E05.HDTV.XviD-QUAY", Quality{"hdtv", 480, "none"}, "QUAY", 1, false},
		{"Harbor.Signal.S02E05.x264-QUAY", Quality{"hdtv", 480, "none"}, "QUAY", 1, false},
		{"Harbor.Signal.S02E05.1080p.BluRay.REMUX.AVC-QUAY", Quality{"bluray", 1080, "remux"}, "QUAY", 1, false},
		{"Harbor.Signal.S02E05.1080i.HDTV.MPEG2-QUAY", Quality{"hdtv", 1080, "rawhd"}, "QUAY", 1, false},
		{"Harbor.Signal.S02E05.DVDRip.XviD-QUAY", Quality{"dvd", 480, "none"}, "QUAY", 1, false},
		{"Harbor.Signal.S02.2160p.NF.WEB.DDP.5.1.h265-QUAY", Quality{"webdl", 2160, "none"}, "QUAY", 1, false},
		{"Harbor.Signal.S02E05.PROPER.720p.WEBRip.x264-QUAY", Quality{"webrip", 720, "none"}, "QUAY", 2, false},
		{"Harbor.Signal.S02E05.REPACK.720p.HDTV.x264-QUAY", Quality{"hdtv", 720, "none"}, "QUAY", 2, true},
		{"[Tidepool] Kite Runners - 07 [540p].mkv", Quality{"hdtv", 480, "none"}, "Tidepool", 1, false},
		{"[Tidepool] Kite Runners - 07 [BD 1080p].mkv", Quality{"bluray", 1080, "none"}, "Tidepool", 1, false},
		{"Harbor.Signal.S02E05.mkv", Quality{"hdtv", 720, "none"}, "", 1, false},
		{"Harbor Signal S02E05", Quality{}, "", 1, false},
		{"Harbor.Signal.S02E05.720p.WEB-DL.x264-QUAY-xpost", Quality{"webdl", 720, "none"}, "QUAY", 1, false},
	} {
		got, err := ParseAttributes(test.release)
		if err != nil {
			t.Fatal(err)
		}
		if got.Quality != test.want || got.Group != test.group || got.Revision.Version != test.version || got.Revision.IsRepack != test.repack {
			t.Errorf("ParseAttributes(%q) = %+v", test.release, got)
		}
	}
	t.Run("source evidence", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			named bool
		}{
			{"Harbor Signal - S01E01 - Pilot 1080p", false},
			{"Harbor Signal - S01E01 - Pilot", false},
			{"Harbor Signal - S01E01 - Pilot.mkv", false},
			{"Harbor Signal - S01E01 - BluRay Memories 1080p", true},
			{"Harbor.Signal.S01E01.1080p.REMUX-QUAY", true},
		} {
			got, err := ParseAttributes(tc.name)
			if err != nil || got.NamedSource != tc.named {
				t.Errorf("ParseAttributes(%q) named source = %t, want %t (err %v)", tc.name, got.NamedSource, tc.named, err)
			}
		}
	})
}

func TestParseLanguages(t *testing.T) {
	for release, want := range map[string][]string{
		"Harbor.Signal.S02E05.720p.HDTV.x264-QUAY":              {"Unknown"},
		"Harbor.Signal.S02E05.FRENCH.720p.HDTV.x264-QUAY":       {"fr"},
		"Harbor.Signal.S02E05.ITA.ENG.1080p.WEB-DL.x264-QUAY":   {"en", "it"},
		"Harbor.Signal.S02E05.German.ML.1080p.WEB-DL.x264-QUAY": {"de", "en"},
		"Harbor.Signal.S02E05.2xUkr.Eng.1080p.WEB-DL-QUAY":      {"en", "uk"},
		"Harbor.Signal.S02E05.ENG.SUBS.720p.HDTV.x264-QUAY":     {"Unknown"},
	} {
		got, err := ParseLanguages(release)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("ParseLanguages(%q) = %v, %v; want %v", release, got, err, want)
		}
	}
}
