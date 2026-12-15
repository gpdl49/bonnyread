package naming

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTVTemplateSelectionAndFolders(t *testing.T) {
	absolute := 7
	templates := TVTemplates{
		ContainerFolder: "{Series TitleYear} {tvdb-{TvdbId}}",
		FileStandard:    "S{Season:00}E{Episode:00} - {Episode Title}",
		FileDaily:       "{Air.Date} - {Episode Title}",
		FileAnime:       "[{absolute:000}] {Episode CleanTitle}",
	}
	series := Series{Title: "The Orchard Watch", TVDBID: 803, Year: 2016}
	for _, test := range []struct {
		name, want, special, anime string
		kind                       SeriesType
		episode                    Episode
		seasonFolder               bool
	}{
		{"standard", "Season 4/S04E03 - Beacon.mkv", "", "", SeriesStandard, Episode{Season: 4, Number: 3, Title: "Beacon"}, true},
		{"daily calendar date", "Season 4/2016.03.08 - Beacon.mkv", "", "", SeriesDaily, Episode{Season: 4, Title: "Beacon", AirDate: "2016-03-08"}, true},
		{"missing date", "Unknown - Beacon.mkv", "", "", SeriesDaily, Episode{Season: 4, Title: "Beacon"}, false},
		{"special on daily series", "Season 00/S00E02 - Beacon.mkv", "Season {season:00}", "", SeriesDaily, Episode{Number: 2, Title: "Beacon"}, true},
		{"default specials folder", "Specials/S00E02 - Beacon.mkv", "", "", SeriesDaily, Episode{Number: 2, Title: "Beacon"}, true},
		{"special without season folders", "S00E02 - Beacon.mkv", "", "", SeriesDaily, Episode{Number: 2, Title: "Beacon"}, false},
		{"anime", "[007] Bells and Dust.mkv", "", "", SeriesAnime, Episode{Season: 4, Title: "Bells & Dust", Absolute: &absolute}, false},
		{"anime missing absolute", "S04E00 - Beacon.mkv", "", "", SeriesAnime, Episode{Season: 4, Title: "Beacon"}, false},
		{"anime format with no absolute", "Beacon.mkv", "", "{Episode Title}", SeriesAnime, Episode{Season: 4, Title: "Beacon"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			scheme := templates
			scheme.SpecialsFolder = test.special
			if test.anime != "" {
				scheme.FileAnime = test.anime
			}
			series.Type = test.kind
			tv := TV{Series: series, Episodes: []Episode{test.episode}}
			got, warnings := RenderTVPath(scheme, tv, test.seasonFolder, Options{}, ".mkv")
			want := "The Orchard Watch (2016) {tvdb-803}/" + test.want
			if got != want || len(warnings) != 0 {
				t.Errorf("got %q (%v), want %q", got, warnings, want)
			}
			checkSafe(t, got, warnings)
		})
	}
	if got, warnings := RenderTVPath(templates, TV{Series: series}, true, Options{}, ".mkv"); got != "" ||
		len(warnings) != 1 || warnings[0].Code != CodeEmptyPath {
		t.Errorf("file without episodes = %q (%v)", got, warnings)
	}
}

func TestTVNumberGroups(t *testing.T) {
	one, two, three := 50, 51, 54
	tv := TV{Series: Series{Type: SeriesAnime}, Episodes: []Episode{
		{Season: 3, Number: 8, Absolute: &three, Title: "Late Call"},
		{Season: 2, Number: 1, Absolute: &one, Title: "Early Call", AirDate: "2019-06-07"},
		{Season: 2, Number: 2, Absolute: &two, Title: "Second Call"},
	}}
	original := slices.Clone(tv.Episodes)
	for _, test := range []struct {
		style RangeStyle
		want  string
	}{
		{"", "s02.E01-.E08 - 050-054"},
		{RangeExtend, "s02.E01-02-08 - 050-051-054"},
		{RangeDuplicate, "s02.E01 - s02.E02 - s02.E08 - 050 - 051 - 054"},
		{RangeRepeat, "s02.E01.E02.E08 - 050-051-054"},
		{RangeScene, "s02.E01-.E02-.E08 - 050-051-054"},
		{RangeEndpoints, "s02.E01-08 - 050-054"},
		{RangePrefixed, "s02.E01-.E08 - 050-054"},
	} {
		got, warnings := Render("s{Season:00}.E{episode:00} - {Absolute:000}", Context{
			TV: &tv, Slot: SlotFileAnime, Options: Options{RangeStyle: test.style},
		})
		if got != test.want || len(warnings) != 0 {
			t.Errorf("style %q: got %q (%v), want %q", test.style, got, warnings, test.want)
		}
	}
	got, warnings := Render("Season {season} / Episodes {episode:00} ({Air-Date})", Context{TV: &tv, Slot: SlotFileStandard})
	if got != "Season 2/Episodes 01-08 (2019-06-07)" || len(warnings) != 0 {
		t.Errorf("ordinary number tokens and first date = %q (%v)", got, warnings)
	}
	if !reflect.DeepEqual(tv.Episodes, original) {
		t.Error("render mutated the linked episodes")
	}
	tv.Episodes[0].Absolute = nil
	got, warnings = Render("{Series TitleYear} - {absolute:000} - S{season}E{episode}", Context{
		TV:   &TV{Series: Series{Type: SeriesAnime, Title: "Oak Lantern"}, Episodes: tv.Episodes},
		Slot: SlotFileStandard,
	})
	if got != "Oak Lantern - S2E1-E8" || len(warnings) != 0 {
		t.Errorf("absolute group with missing number = %q (%v)", got, warnings)
	}
}

func TestTVTitleJoinsAndBudgets(t *testing.T) {
	tv := TV{Episodes: []Episode{
		{Number: 1, Title: "Winter Signal: Part 1"},
		{Number: 2, Title: "Winter Signal: Pt. 2"},
		{Number: 3, Title: "Long Distance Beacon"},
		{Number: 4, Title: "Afterlight"},
	}}
	for template, want := range map[string]string{
		"{Episode Title}":      "Winter Signal + Long Distance Beacon + Afterlight",
		"{Episode CleanTitle}": "Winter Signal and Long Distance Beacon and Afterlight",
		"{Episode Title:27}":   "Winter Signal…Afterlight",
		"{Episode Title:19}":   "Winter Signal…",
		"{Episode Title:9}":    "Winter…",
		"{episode.title:27}":   "winter.signal…afterlight",
	} {
		if got, warnings := Render(template, Context{TV: &tv, Slot: SlotFileStandard}); got != want || len(warnings) != 0 {
			t.Errorf("%s = %q (%v), want %q", template, got, warnings, want)
		}
	}
	tv.Series.Title = strings.Repeat("界", 76)
	got, warnings := Render("{Series Title} - {Episode Title}", Context{TV: &tv, Slot: SlotFileStandard, Extension: ".mkv"})
	want := tv.Series.Title + " - Winter Signal….mkv"
	if got != want || len(warnings) != 1 || warnings[0].Code != CodeTokenShortened {
		t.Errorf("byte budget = %q (%v), want %q", got, warnings, want)
	}
	checkSafe(t, got, warnings)
	tv.Episodes = []Episode{{Number: 1, Title: "(1)"}, {Number: 2, Title: "(2)"}}
	if got, _ := Render("{Episode Title}", Context{TV: &tv, Slot: SlotFileStandard}); got != "(1) + (2)" {
		t.Errorf("part-only title fallback = %q", got)
	}
}

func TestTVCommonAndSeriesTokens(t *testing.T) {
	tv := TV{
		Series: Series{Title: "The Æther Station (2040)", Year: 2041, IMDbID: "tt2045", TMDbID: 56, TVMazeID: 93},
		File: EpisodeFile{
			QualityTitle: "WEB-720p", QualityProper: true, ReleaseGroup: "Drift",
			CustomFormats: []string{"Wide", "High"}, MediaInfo: &MediaInfo{VideoCodec: "AV1", AudioLanguages: []string{"en", "gl"}},
		},
	}
	got, warnings := Render("{Series TitleTheYear} [{ImdbId}] [{TmdbId:000}] [{TvmazeId}] [{Quality Full}] [{Custom Format:Wide}] {MediaInfo VideoCodec}{MediaInfo AudioLanguages} {-Release Group}",
		Context{TV: &tv, Slot: SlotFileStandard})
	want := "Æther Station, The (2040) [tt2045] [056] [93] [WEB-720p Proper] [Wide] AV1[EN+GL] -Drift"
	if got != want || len(warnings) != 0 {
		t.Errorf("got %q (%v), want %q", got, warnings, want)
	}
}

func TestTVFileUsesSuppliedProbeAndOriginalFilename(t *testing.T) {
	tv := TV{
		Series:   Series{Type: SeriesStandard},
		Episodes: []Episode{{Season: 2, Number: 7}},
		File: EpisodeFile{
			OriginalFilename: "night-shift",
			MediaInfo: &MediaInfo{
				VideoCodec: "AV1", VideoDynamicRange: "HDR", AudioCodec: "Opus",
				AudioLanguages:    []string{"en", "en"},
				SubtitleLanguages: []string{"und", "sv", "fi", "sv"},
			},
		},
	}
	templates := TVTemplates{
		FileStandard: "S{season:00}E{episode:00} {Original Title} {MediaInfo VideoDynamicRange} {MediaInfo Full} {MediaInfo SubtitleLanguages:FI+SV}{-Release Group}",
	}
	got, warnings := RenderTVFile(templates, tv, Options{}, ".mkv")
	const want = "S02E07 night-shift HDR AV1 Opus [SV+FI] [FI+SV].mkv"
	if got != want || len(warnings) != 0 {
		t.Errorf("TV file = %q (%v), want %q", got, warnings, want)
	}
}

func TestValidateTVSlots(t *testing.T) {
	for _, test := range []struct {
		slot      Slot
		good, bad string
	}{
		{SlotContainerFolder, "{Series Title}", "{Series Title} {season}"},
		{SlotSubFolderSeason, "Season {Season:00} {TvdbId}", "Season {Season:00} {Release Group}"},
		{SlotSubFolderSpecials, "Specials", "Specials {Air Date}"},
		{SlotFileStandard, "{season} {episode}", "{Series Title} {Episode Title}"},
		{SlotFileDaily, "{Air Date}", "{Series Title} {episode}"},
		{SlotFileAnime, "{absolute:000}", "{Series Title} {absolute:7}"},
	} {
		if issues := ValidateTV(test.good, test.slot); HasErrors(issues) {
			t.Errorf("valid %s template %q: %+v", test.slot, test.good, issues)
		}
		if issues := ValidateTV(test.bad, test.slot); !HasErrors(issues) {
			t.Errorf("invalid %s template %q accepted", test.slot, test.bad)
		}
	}
	if !HasErrors(ValidateTV("Season", SlotSubFolderSeason)) || !HasErrors(ValidateTV("", SlotSubFolderSpecials)) {
		t.Error("invalid season or specials template accepted")
	}
	if !HasErrors(ValidateOptions(Options{RangeStyle: "bad"})) {
		t.Error("invalid range style accepted")
	}
	if !HasErrors(Validate("{Series Title}", SlotContainerFolder)) {
		t.Error("TV token accepted in movie validation")
	}
}
