package movie_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/releaseparser"
	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
)

func loadCorpus(tb testing.TB) releaseparser.Corpus {
	tb.Helper()
	manifest, err := os.Open("../../../testdata/release-parser/provenance.json")
	if err != nil {
		tb.Fatal(err)
	}
	defer manifest.Close()
	provenance, err := releaseparser.LoadProvenance(manifest)
	if err != nil {
		tb.Fatal(err)
	}
	data, err := os.Open("../../../testdata/release-parser/movie.json")
	if err != nil {
		tb.Fatal(err)
	}
	defer data.Close()
	corpus, err := releaseparser.LoadCorpus(data, provenance)
	if err != nil {
		tb.Fatal(err)
	}
	return corpus
}

func TestSyntheticMovieCorpus(t *testing.T) {
	corpus := loadCorpus(t)
	report := releaseparser.Evaluate(corpus, releaseparser.MovieFacts)
	if !report.Conforms() {
		for _, finding := range report.Findings {
			t.Errorf("%s %s: %s, want %s, got %s (%s)",
				finding.CaseID, finding.Axis, finding.Result, finding.Want, finding.Got, finding.Detail)
		}
	}
}

func TestParseMovieStructure(t *testing.T) {
	tests := []struct {
		release, title, group, hash string
		year, tmdb                  int
		editions                    []string
	}{
		{"【KITE】Écluse.1997.(1998).1080p.WEB-DL.x264.[cafef00d].mkv", "Écluse 1997", "KITE", "CAFEF00D", 1998, 0, nil},
		{"[KITE] Écluse v2 [BluRay] [deadbeef]", "Écluse", "KITE", "DEADBEEF", 0, 0, nil},
		{"Écluse.Directors.Cut.2021.1080p.BluRay.x264-BONNY", "Écluse", "BONNY", "", 2021, 0, []string{"Directors Cut"}},
		{"Écluse [1801] {tmdb-42}", "Écluse", "", "", 1801, 42, nil},
		{"2024 Écluse 1080p WEB-DL x264", "Écluse", "", "", 2024, 0, nil},
		{"Écluse.2024.1080p.WEB-DL.x264-GRP-TEAM-NZBGeek", "Écluse", "GRP-TEAM", "", 2024, 0, nil},
		{"Écluse.2024.1080p.WEB-DL", "Écluse", "", "", 2024, 0, nil},
	}
	for _, tt := range tests {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != tt.title || got.Year != tt.year || got.TMDbID != tt.tmdb ||
				got.Attributes.Group != tt.group || got.Attributes.Hash != tt.hash || !slices.Equal(got.Editions, tt.editions) {
				t.Errorf("unexpected parse: %+v", got)
			}
		})
	}
}

func TestParseUsesMetadataForAttributes(t *testing.T) {
	release, err := movie.Parse("Proper.French.Harbor.2024.MULTI.GERMAN.2160p.WEB-DL.HDR10+.DV.HLG.AV1-ENGLISH")
	if err != nil {
		t.Fatal(err)
	}
	attrs := release.Attributes
	if release.Title != "Proper French Harbor" || attrs.Source != "webdl" || attrs.Resolution != 2160 ||
		attrs.ResolutionInferred || attrs.Codec != "av1" || attrs.Group != "ENGLISH" || !attrs.Multi || !slices.Equal(attrs.Languages, []string{"de"}) ||
		!slices.Equal(attrs.HDR, []string{"hdr10plus", "dolby_vision", "hlg"}) || attrs.Revision.Version != 1 {
		t.Fatalf("unexpected parse: %+v", release)
	}
}

func TestParseRejectsHashFamilies(t *testing.T) {
	for _, title := range []string{"0123456789abcdef0123456789abcdef.nzb", "abcabcdefg01234567890xyz", "ABCDEFGHJKL101",
		"abcdefghijkl012", "Backup_123456S10-20", "123", "ABC-XYZ-noise", "b00bs"} {
		release, err := movie.Parse(title)
		if err != nil || !release.Attributes.Obfuscated || release.Title != "" {
			t.Errorf("%q: got %+v, %v", title, release, err)
		}
	}
}

func FuzzMovieParse(f *testing.F) {
	for _, fixture := range loadCorpus(f).Cases {
		f.Add(fixture.Title)
	}
	f.Add(strings.Repeat(" .-_", 1000))
	f.Add("[" + strings.Repeat("[a", 2000))
	f.Add("A" + strings.Repeat(".Extended.Cut", 300))
	f.Add("A" + strings.Repeat(".German", 580))
	f.Add("Title.2024.1080p." + strings.Repeat("LONG-", 810))
	f.Add("Title.2024.1080p.WEB-DL.x264" + strings.Repeat("-RP", 1300) + "-OTHER")
	f.Add("Title.2024.1080p.WEB-DL.x264" + strings.Repeat("-RP", 1300))
	f.Add(strings.Repeat("x", movie.MaxTitleBytes+1))
	f.Fuzz(func(t *testing.T, input string) {
		parsed, err := movie.Parse(input)
		if len(input) > movie.MaxTitleBytes || !utf8.ValidString(input) {
			if !errors.Is(err, movie.ErrInvalidTitle) || parsed.Title != "" {
				t.Fatalf("invalid input produced a title or unexpected error: %v", err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
	})
}

func BenchmarkMovieSyntheticCorpus(b *testing.B) {
	cases := loadCorpus(b).Cases
	b.ReportAllocs()
	samples := make([]time.Duration, 0, len(cases)*128)
	index := 0
	for b.Loop() {
		start := time.Now()
		if _, err := movie.Parse(cases[index].Title); err != nil {
			b.Fatalf("%s: %v", cases[index].ID, err)
		}
		if len(samples) < cap(samples) {
			samples = append(samples, time.Since(start))
		}
		index = (index + 1) % len(cases)
	}
	slices.Sort(samples)
	b.ReportMetric(float64(samples[(len(samples)-1)/2].Nanoseconds()), "p50-ns/op")
}

func TestParseMovieQualityNearTitleBoundary(t *testing.T) {
	tests := []struct {
		release, title, source string
		resolution             int
		inferred               bool
	}{
		{"Fern Cartography DSR x264", "Fern Cartography DSR", "hdtv", 480, true},
		{"[Prism] Evening.Tram.UHD.BluRay.REMUX", "Evening Tram UHD", "bluray", 2160, false},
		{"Frosted Basin [BluRay1080p]", "Frosted Basin [BluRay1080p]", "bluray", 1080, false},
		{"[JuniperText] Painted Sundial (1920x1080_Blu-ray_FLAC) [e2e9d2db].mkv", "Painted Sundial", "bluray", 1080, false},
	}
	for _, tt := range tests {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			attrs := got.Attributes
			if got.Title != tt.title || attrs.Source != tt.source || attrs.Resolution != tt.resolution || attrs.ResolutionInferred != tt.inferred {
				t.Fatalf("unexpected parse: %+v", got)
			}
		})
	}
}

// Radarr's QualityParser returns DVD for a DVD source match before any
// remux handling, so a DVD remux keeps the DVD source. Blu-ray and HD DVD
// remuxes stay Blu-ray remuxes. A yearless title must see the DVD tag too.
func TestParseMovieDVDRemuxKeepsDVDSource(t *testing.T) {
	tests := []struct {
		release, title, source, modifier string
		year                             int
	}{
		{"Copper Kettle AKA The Kettle S01 NTSC DVD DD5.1 MPEG-2 REMUX-GRP", "Copper Kettle", "dvd", "none", 0},
		{"Copper.Kettle.1998.PAL.DVD9.REMUX.DD5.1-GRP", "Copper Kettle", "dvd", "none", 1998},
		{"Copper.Kettle.2007.1080p.HD.DVD.REMUX.VC-1-GRP", "Copper Kettle", "bluray", "remux", 2007},
		{"Copper.Kettle.2007.1080p.BluRay.REMUX.AVC-GRP", "Copper Kettle", "bluray", "remux", 2007},
	}
	for _, tt := range tests {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			attrs := got.Attributes
			if got.Title != tt.title || got.Year != tt.year || attrs.Source != tt.source || attrs.Modifier != tt.modifier {
				t.Fatalf("unexpected parse: %+v", got)
			}
		})
	}
}

func TestParseMovieGroupBeforeTrailingAnnotation(t *testing.T) {
	tests := []struct {
		suffix, group string
		tmdb          int
	}{
		{"-MARSH [www.meadow.example]", "MARSH", 0},
		{"-MARSH [eztv]-[eztv.example]", "MARSH", 0},
		{"-MARSH English", "MARSH", 0},
		{"-MARSH_English", "MARSH", 0},
		{"-MARSH.English", "MARSH", 0},
		{".-Blu-wren.mkv", "Blu-wren", 0},
		{"-REED1080p", "REED1080p", 0},
		{" [Amber Finch]", "", 0},
		{" [tmdb-92173]", "", 92173},
		{"-[YTS.MX]", "YTS.MX", 0},
	}
	for _, tt := range tests {
		t.Run(tt.suffix, func(t *testing.T) {
			got, err := movie.Parse("Moss.Lantern.2021.1080p.BluRay.x264" + tt.suffix)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != "Moss Lantern" || got.Year != 2021 || got.Attributes.Group != tt.group || got.TMDbID != tt.tmdb {
				t.Fatalf("unexpected parse: %+v", got)
			}
			if strings.HasSuffix(tt.suffix, "English") && !slices.Contains(got.Attributes.Languages, "en") {
				t.Fatalf("missing trailing language: %+v", got.Attributes)
			}
		})
	}
}
