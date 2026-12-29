package quality

import (
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"testing"
)

func TestDeriveFromParsedTitles(t *testing.T) {
	// Invented titles; each pins one row of the Derive table through the
	// runtime parser (EVL-032: Derive(Parse(title)) == expected).
	tests := []struct{ title, want string }{
		{"Paper.Lanterns.2021.1080p.WEB-DL.H264-Grp", "WEBDL-1080p"},
		{"Paper.Lanterns.2021.720p.WEB-DL.H264-Grp", "WEBDL-720p"},
		{"Paper.Lanterns.2021.2160p.WEBRip.x265-Grp", "WEBRip-2160p"},
		{"Paper.Lanterns.2021.1080p.BluRay.x264-Grp", "Bluray-1080p"},
		{"Paper.Lanterns.2021.576p.BluRay.x264-Grp", "Bluray-576p"},
		{"Paper.Lanterns.2021.1080p.BluRay.REMUX.AVC-Grp", "Remux-1080p"},
		{"Paper.Lanterns.2021.2160p.UHD.BluRay.REMUX.HEVC-Grp", "Remux-2160p"},
		{"Paper.Lanterns.2021.720p.HDTV.x264-Grp", "HDTV-720p"},
		{"Paper.Lanterns.2021.HDTV.x264-Grp", "SDTV"},
		{"Paper.Lanterns.2021.DVDRip.x264-Grp", "DVD"},
		{"Paper.Lanterns.2021.CAM.x264-Grp", "CAM"},
		{"Paper.Lanterns.2021.1080p.x264-Grp", "HDTV-1080p"},
		{"Paper.Lanterns.2021.x264-Grp", Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			parsed, err := (arr.Engine{}).ParseMovie(tt.title)
			if err != nil {
				t.Fatal(err)
			}
			a := parsed.Attributes
			if got := Derive(a.Source, a.Resolution, a.Modifier); got != tt.want {
				t.Errorf("Derive(%q, %d, %q) = %q, want %q", a.Source, a.Resolution, a.Modifier, got, tt.want)
			}
		})
	}
}

func TestDeriveCollapsesAliases(t *testing.T) {
	if got := Derive("bluray", 1080, "remux"); got != "Remux-1080p" {
		t.Errorf("bluray remux = %q", got)
	}
	if got := Derive("hdtv", 1080, "rawhd"); got != "Raw-HD" {
		t.Errorf("raw-hd = %q", got)
	}
	if got := Derive("bluray", 0, "brdisk"); got != "BR-DISK" {
		t.Errorf("br-disk = %q", got)
	}
}

func TestCatalogueIDsAreUniqueAndDerivable(t *testing.T) {
	seen := map[string]bool{}
	for _, q := range Movie() {
		if seen[q.ID] {
			t.Fatalf("duplicate quality %q", q.ID)
		}
		seen[q.ID] = true
		if _, ok := Lookup(q.ID); !ok {
			t.Fatalf("Lookup(%q) failed", q.ID)
		}
	}
	if _, ok := Lookup("WEBDL-9000p"); ok {
		t.Fatal("unknown quality was found")
	}
}
