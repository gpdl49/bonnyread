package arr

import "testing"

func TestTVCutoffFactsUseFullParserQuality(t *testing.T) {
	engine := Engine{}
	for _, name := range []string{
		"Harbor.Signal.S01E02.720p.WEB-DL-QUAY",
		"Harbor.Signal.S01E02.1080p.PROPER.WEB-DL-FERRY",
		"Harbor.Signal.S01E02.2160p.COMPLETE.UHD.BluRay.HEVC-FERRY",
		"Pilot HDTV",
		"Pilot 1080p",
		"Pilot",
		"mkv.p0801.20E10S.langiS.robraH",
	} {
		full, err := engine.ParseTVRelease(name)
		if err != nil {
			t.Fatal(err)
		}
		cutoff, err := engine.ParseTVCutoffFacts(name)
		if err != nil {
			t.Fatal(err)
		}
		got, want := cutoff.Attributes, full.Attributes
		if got.Source != want.Source || got.Resolution != want.Resolution || got.Modifier != want.Modifier || cutoff.NamedSource != full.NamedSource {
			t.Errorf("%q cutoff quality %+v disagrees with full parse %+v", name, got, want)
		}
	}
}
