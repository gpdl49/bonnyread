package movie_test

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr/movie"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/contracttest"
)

func loadCorpus(tb testing.TB) releaseparser.Corpus {
	tb.Helper()
	manifest, err := os.Open("../../../../../testdata/release-parser/provenance.json")
	if err != nil {
		tb.Fatal(err)
	}
	defer manifest.Close()
	provenance, err := releaseparser.LoadProvenance(manifest)
	if err != nil {
		tb.Fatal(err)
	}
	data, err := os.Open("../../../../../testdata/release-parser/movie.json")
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
	report := releaseparser.Evaluate(corpus, (contracttest.Projection{Engine: arr.Engine{}}).MovieFacts)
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
// remux handling, so a DVD remux keeps the DVD source. A DVD5/DVD9/DVD-R
// tag is Radarr's DVD-R quality, which carries the remux modifier. Blu-ray
// and HD DVD remuxes stay Blu-ray remuxes. A yearless title must see the
// DVD tag too.
func TestParseMovieDVDRemuxKeepsDVDSource(t *testing.T) {
	tests := []struct {
		release, title, source, modifier string
		year                             int
	}{
		{"Copper Kettle AKA The Kettle S01 NTSC DVD DD5.1 MPEG-2 REMUX-GRP", "Copper Kettle", "dvd", "none", 0},
		{"Copper.Kettle.1998.PAL.DVD9.REMUX.DD5.1-GRP", "Copper Kettle", "dvd", "remux", 1998},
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
		{"-MARSH archive note", "MARSH", 0},
		{"-MARSH [ae0f8f09]", "", 0},
		{" [REPACK]", "REPACK", 0},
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

// Radarr keeps the dots of single-letter acronyms and "Dr." in titles and
// reads underscores as spaces (ParseMovieMatchCollection).
func TestParseMovieTitleAcronyms(t *testing.T) {
	tests := []struct{ release, title string }{
		{"Quill.Harbor.from.U.N.I.T.2019.1080p.BluRay.x264-GRP", "Quill Harbor from U.N.I.T."},
		{"R.O.O.K.2013.720p.BluRay.x264-GRP", "R.O.O.K."},
		{"Q.R.S.2.2013.LIMITED.720p.BluRay.x264-GRP", "Q.R.S. 2"},
		{"Return.to.L.A.1990.1080p.BluRay", "Return to L.A."},
		{"A.I.Quill.Harbor.(2001)", "A.I. Quill Harbor"},
		{"3.Nights.in.L.A.1996.GERMAN.DL.720p.WEB.H264-GRP", "3 Nights in L.A."},
		{"Die.Reise.des.Dr.Lindqvist.2020.German.DL.1080p.WEBRip.x264-GRP", "Die Reise des Dr. Lindqvist"},
		{"Plan.B.2021.1080p.WEB-DL.x264-GRP", "Plan B"},
		{"Q_R_S_2013_720p_BluRay_x264-GRP", "Q R S"},
	}
	for _, tt := range tests {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != tt.title {
				t.Fatalf("title %q, want %q", got.Title, tt.title)
			}
		})
	}
}

func TestParseMovieLateYears(t *testing.T) {
	tests := []struct {
		release, title string
		year           int
	}{
		// After a German tracker tag Radarr takes the first later year.
		{"Der.Quill.German.Bluray.Some.Extra.Words.2001", "Der Quill", 2001},
		// A yearless name may carry the year after its technical tags.
		{"Quill Harbor FRENCH BluRay 720p 2016 abcde", "Quill Harbor FRENCH", 2016},
		// A year inside the trailing release group never counts.
		{"Quill.Harbor.1080p.WEB-DL.x264-Quill.Harbor.2024", "Quill Harbor", 0},
	}
	for _, tt := range tests {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			if got.Title != tt.title || got.Year != tt.year {
				t.Fatalf("got %q (%d), want %q (%d)", got.Title, got.Year, tt.title, tt.year)
			}
		})
	}
}

func TestParseHashedAnimeTitleKeepsParentheses(t *testing.T) {
	got, err := movie.Parse("[Grp] Quill 2.22 - Harbor (Not) Found (1080p BD HEVC FLAC) [1A2B3C4D].mkv")
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Quill 2 22 - Harbor (Not) Found" || got.Attributes.Group != "Grp" || got.Attributes.Hash != "1A2B3C4D" {
		t.Fatalf("unexpected parse: %+v", got)
	}
}

// The quality follows Radarr's QualityParser on the whole title, except that
// a release group that names a quality by itself is masked and a bare codec
// stays Unknown. A group such as TV that names none stays in place, so the
// whole SD-TV or HD-TV token still names the source.
func TestParseMovieQualityFollowsRadarr(t *testing.T) {
	tests := []struct {
		release, source string
		resolution      int
		modifier        string
	}{
		{"Quill.Harbor.2013.BDISO", "bluray", 1080, "brdisk"},
		{"Quill.Harbor.2014.1080p.Blu-ray.AVC.DTS-HD.MA.5.1-GRP", "bluray", 1080, "brdisk"},
		{"Quill.Harbor.2009.1080i.HDTV.AAC2.0.MPEG2-GRP", "hdtv", 1080, "rawhd"},
		{"Quill.Harbor.2007.DVD5.NTSC", "dvd", 480, "remux"},
		{"Quill.Harbor.2007.DVDRip.XviD-GRP", "dvd", 0, "none"},
		{"Quill.Harbor.2020.1080p.AMZN.WEB.", "webdl", 1080, "none"},
		{"Quill Harbor - 2020 1080p Viva MKV WEB", "webdl", 1080, "none"},
		{"Quill Harbor S01E01 [WEBDL].mkv", "webdl", 720, "none"},
		{"Quill Harbor S01E01 [HDTV]", "hdtv", 720, "none"},
		{"Quill.Harbor.S02E15.avi", "hdtv", 480, "none"},
		{"Quill.Harbor.S03E01.Episode.Name.m2ts", "bluray", 720, "none"},
		{"[Grp] Quill Harbor (540p) [AB12CD34].mkv", "webdl", 480, "none"},
		{"Quill.Harbor.US.S12E17.HR.WS.PDTV.X264-GRP", "hdtv", 720, "none"},
		{"Quill.Harbor.2024.1080p.x264-WEBDL", "hdtv", 1080, "none"},
		{"Quill Harbor 2019 SD-TV", "hdtv", 480, "none"},
		{"Quill Harbor 2019 HD-TV", "hdtv", 720, "none"},
		{"Quill.Harbor.2021.x264-GRP", "", 0, "none"},
	}
	for _, tt := range tests {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			a := got.Attributes
			if a.Source != tt.source || a.Resolution != tt.resolution || a.Modifier != tt.modifier {
				t.Fatalf("got %q %d %q, want %q %d %q", a.Source, a.Resolution, a.Modifier, tt.source, tt.resolution, tt.modifier)
			}
		})
	}
}

// Radarr's exception group lists at the pin, including numeric names.
func TestParseMovieExceptionGroups(t *testing.T) {
	tests := []struct{ release, group string }{
		{"Quill Harbor (2009) (2160p BluRay x265 10bit HDR FreetheFish)", "FreetheFish"},
		{"Quill Harbor (2015) [BDRemux 1080p AVC ES-EN DTS-HD MA 5.1 Subs][HDO]", "HDO"},
		{"Quill Harbor 2024 2160p WEB-DL DoVi HDR10+ H265 DDP 5.1 Atmos-126811", "126811"},
		{"Quill Harbor 2017 [Koten_Gars] [Blu-ray][MKV][h264][1080p][TrueHD 5.1]", "Koten_Gars"},
		{"Quill Harbor (2024) 2160p WEB-DL ESP DD+ 5.1 H.265-Eml HDTeam", "Eml HDTeam"},
		{"Quill Harbor 2024 mUHD 10Bits DoVi HDR10 2160p BluRay DD 5 1 x265 TMd", "TMd"},
	}
	for _, tt := range tests {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			if got.Attributes.Group != tt.group {
				t.Fatalf("group %q, want %q", got.Attributes.Group, tt.group)
			}
		})
	}
}

func TestParseRevision(t *testing.T) {
	for _, tt := range []struct {
		release string
		want    movie.Revision
	}{
		{"Quiet.Orchard.2019.1080p.WEB-DL-GRP", movie.Revision{Version: 1}},
		{"Quiet.Orchard.2019.PROPER.1080p.WEB-DL-GRP", movie.Revision{Version: 2}},
		{"Quiet.Orchard.2019.REPACK.1080p.WEB-DL-GRP", movie.Revision{Version: 2, IsRepack: true}},
		{"Quiet.Orchard.2019.REPACK3.1080p.WEB-DL-GRP", movie.Revision{Version: 4, IsRepack: true}},
		{"Quiet.Orchard.2019.RERIP2.1080p.BluRay-GRP", movie.Revision{Version: 3, IsRepack: true}},
		{"Quiet.Orchard.2019.REAL.REAL.PROPER.720p.HDTV-GRP", movie.Revision{Real: 2, Version: 2}},
		{"Quiet.Orchard.2019.real.proper.720p.HDTV-GRP", movie.Revision{Version: 2}}, // REAL is case-sensitive
		// Without a year the title span is uncertain, so tags inside it still count.
		{"Quiet.Orchard.REAL.PROPER.720p.HDTV-GRP", movie.Revision{Real: 1, Version: 2}},
		{"Quiet Orchard S02E03 REPACK 720p HDTV x264 GRP", movie.Revision{Version: 2, IsRepack: true}},
		// A year anchors the title, so a title word is not a revision tag.
		{"Proper.Real.Harbor.2019.1080p.WEB-DL-GRP", movie.Revision{Version: 1}},
		{"Quiet.Orchard.2019.720p.HDTV.x264-REPACK-GRP", movie.Revision{Version: 2, IsRepack: true}},
		// Anime versions need a digit or an opening bracket before the v.
		{"[Fansub] Quiet Orchard - 04v2 (1080p) [0A1B2C3D]", movie.Revision{Version: 2}},
		{"Quiet Orchard - 2019v3 - (BD 1080p) [Fansub]", movie.Revision{Version: 3}},
		{"[Fansub] Quiet Orchard [v2] [BD 1080p]", movie.Revision{Version: 2}},
		{"[Fansub] Quiet Orchard v2 [BD1080p][0A1B2C3D]", movie.Revision{Version: 1}},
		{"Quiet Orchard - 04v2 PROPER (1080p)", movie.Revision{Version: 3}},
		{"Quiet_Orchard_2019_PROPER_720p_HDTV-GRP", movie.Revision{Version: 2}},
	} {
		t.Run(tt.release, func(t *testing.T) {
			got, err := movie.Parse(tt.release)
			if err != nil {
				t.Fatal(err)
			}
			if got.Attributes.Revision != tt.want {
				t.Errorf("revision %+v, want %+v", got.Attributes.Revision, tt.want)
			}
		})
	}
}

// The titles are original. Each token is one the pinned Radarr LanguageParser
// recognises that the movie rules did not.
func TestParseMovieRadarrLanguages(t *testing.T) {
	for _, tc := range []struct {
		title string
		want  []string
	}{
		{"Copper Lantern 2011 Persian 1080p WEB-DL-Grp", []string{"fa"}},
		{"Copper.Lantern.2011.BENGALI.720p.WEBRip-Grp", []string{"bn"}},
		{"Copper.Lantern.2011.Tel.WEBRip-Grp", []string{"te"}},
		{"Copper.Lantern.2011.Malayalam.1080p.WEB-DL-Grp", []string{"ml"}},
		{"Copper.Lantern.2011.Kannada.1080p.WEB-DL-Grp", []string{"kn"}},
		{"Copper.Lantern.2011.Albanian.1080p.WEB-DL-Grp", []string{"sq"}},
		{"Copper.Lantern.2011.Afrikaans.1080p.WEB-DL-Grp", []string{"af"}},
		{"Copper.Lantern.2011.Marathi.720p.WEBRip-Grp", []string{"mr"}},
		{"Copper.Lantern.2011.720p.Tagalog.WEB-DL-Grp", []string{"tl"}},
		{"Copper.Lantern.2011.720p.Urdu.WEB-DL-Grp", []string{"ur"}},
		{"Copper.Lantern.2011.Rumantsch.WEB-DL-Grp", []string{"rm"}},
		{"Copper Lantern 2011 Romansch WEB-DL-Grp", []string{"rm"}},
		{"Copper.Lantern.2011.Khalkha.WEB-DL-Grp", []string{"mn"}},
		{"Copper.Lantern.2011.Georgian.WEB-DL-Grp", []string{"ka"}},
		{"Copper.Lantern.2011.KAT.WEB-DL-Grp", []string{"ka"}},
		{"Copper.Lantern.2011.lv.WEBRip-Grp", []string{"lv"}},
		{"Copper.Lantern.2011.1080p.WEB-DL.LAV.RUS-Grp", []string{"lv", "ru"}},
		{"Copper.Lantern.2011.1080p.WEB-DL.Lat.Eng-Grp", []string{"en", "lv"}},
		{"Copper.Lantern.2011.Georgian.Subs.WEB-DL-Grp", []string{"Unknown"}},
		{"Copper.Lantern.2011.Latino.WEB-DL-Grp", []string{"Unknown"}},
		{"Copper.Lantern.2011.720p.RoDubbed.WEB-DL-Grp", []string{"ro"}},
		{"Copper.Lantern.2011.720p.HebDubbed.WEB-DL-Grp", []string{"he"}},
		{"Copper.Lantern.2011.PL.DUB.720p.WEB-DL-Grp", []string{"pl"}},
		{"Copper.Lantern.2011.LEKPL.720p.WEB-DL-Grp", []string{"pl"}},
		{"Copper.Lantern.2011.Català.720p.WEB-DL-Grp", []string{"ca"}},
		{"Copper.Lantern.2011.Catala.720p.WEB-DL-Grp", []string{"ca"}},
		{"Copper.Lantern.2011.VIE.720p.WEB-DL-Grp", []string{"vi"}},
		{"Copper.Lantern.2011.KOR.720p.WEB-DL-Grp", []string{"ko"}},
		{"Copper Lantern 2011 BDRip 720p 3xUkr Grp", []string{"uk"}},
		{"Copper Lantern 2011 EN 720p WEB-DL-Grp", []string{"en"}},
		{"Copper Lantern 2011 [720p AVC ES DTS-HD MA 5.1]-Grp", []string{"es"}},
		// Case-sensitive tags: lowercase en and es are words, and ES after
		// DTS is the DTS-ES format.
		{"Copper Lantern 2011 en 720p WEB-DL-Grp", []string{"Unknown"}},
		{"Copper Lantern 2011 720p DTS-ES WEB-DL-Grp", []string{"Unknown"}},
		// A language tag with a second part is not a group, so it is read.
		{"Copper.Lantern.2011.DVDRip.x264-Eng-2", []string{"en"}},
	} {
		got, err := movie.Parse(tc.title)
		if err != nil {
			t.Fatalf("%s: %v", tc.title, err)
		}
		languages := slices.Sorted(slices.Values(got.Attributes.Languages))
		if !slices.Equal(languages, tc.want) {
			t.Errorf("%s: languages %v, want %v", tc.title, languages, tc.want)
		}
	}
}

// A year that opens a bracket of metadata ends the title when no other rule
// matched. The titles are original.
func TestParseMovieOpenBracketYear(t *testing.T) {
	for _, tc := range []struct {
		title string
		year  int
	}{
		{"Copper.Lantern [1987, BDRip 720p] Dub + Sub", 1987},
		{"Copper.Lantern.[2004.BDRemux.1080p].Dub", 2004},
	} {
		got, err := movie.Parse(tc.title)
		if err != nil {
			t.Fatalf("%s: %v", tc.title, err)
		}
		if got.Rejected || got.Title != "Copper Lantern" || got.Year != tc.year {
			t.Errorf("%s: %+v", tc.title, got)
		}
	}
	// A digit after the separator is not a year that ends the title.
	if got, _ := movie.Parse("Copper.Lantern [1987 2] BDRip"); got.Year == 1987 && !got.Rejected {
		t.Errorf("bracket year before a digit: %+v", got)
	}
}
