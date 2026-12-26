package pcdcodec

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/profiles/merge"
)

func TestLanguageRoundTrip(t *testing.T) {
	for name := range languages {
		code, ok := Language(name)
		if !ok {
			t.Fatalf("%q does not decode", name)
		}
		back, ok := LanguageName(code)
		if !ok || back != name {
			t.Fatalf("%q → %q → %q", name, code, back)
		}
	}
	if code, ok := Language("Original"); !ok || code != "original" {
		t.Fatalf("Original decodes to %q", code)
	}
	if _, ok := Language("Klingon"); ok {
		t.Fatal("an unknown language decoded")
	}
}

func TestDomainRoundTrip(t *testing.T) {
	for _, arr := range []string{"all", "radarr", "sonarr", "lidarr", "readarr", "whisparr"} {
		d, ok := Domain(arr)
		if !ok {
			t.Fatalf("%q does not decode", arr)
		}
		back, ok := ArrType(d)
		if !ok || back != arr {
			t.Fatalf("%q → %q → %q", arr, d, back)
		}
	}
	if _, ok := ArrType(merge.DomainAudiobook); ok {
		t.Fatal("audiobook has no upstream arr_type")
	}
}

func TestQuality(t *testing.T) {
	if !Quality("Bluray-1080p") || Quality("Bluray-9000p") {
		t.Fatal("quality lookup")
	}
}
