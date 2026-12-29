package facts

import (
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

// Titles are invented for Bonnyread.
func TestMovieFacts(t *testing.T) {
	f, err := Movie(arr.Engine{}, "Lantern.Harbor.2021.Extended.1080p.HDTV.x264-QUAYSIDE", cond.Facts{}, Item{})
	if err != nil {
		t.Fatal(err)
	}
	checks := []struct {
		name string
		got  cond.Known[string]
		want string
	}{
		{"group", f.ReleaseGroup, "QUAYSIDE"},
		{"parsed title", f.ParsedTitle, "Lantern Harbor"},
		{"source", f.Source, "television"},
		{"resolution", f.Resolution, "1080p"},
		{"modifier", f.QualityModifier, "none"},
		{"codec", f.Codec, "h264"},
		{"release type", f.ReleaseType, ""},
	}
	for _, c := range checks {
		if !c.got.Known || c.got.Value != c.want {
			t.Errorf("%s = %+v, want %q", c.name, c.got, c.want)
		}
	}
	if !f.Editions.Known || !slices.Equal(f.Editions.Value, []string{"Extended"}) {
		t.Errorf("editions = %+v", f.Editions)
	}
	if !f.Year.Known || f.Year.Value != 2021 {
		t.Errorf("year = %+v", f.Year)
	}
	if !f.Languages.Known || !slices.Equal(f.Languages.Value, []string{"Unknown"}) {
		t.Errorf("languages = %+v", f.Languages)
	}
	// Release metadata acquisition does not supply stays Unknown.
	if f.Size.Known || f.IndexerFlags.Known || f.Audio.Known {
		t.Error("unsupplied facts became known")
	}
	if !f.Quality.Known || f.Quality.Value != "HDTV-1080p" {
		t.Errorf("quality = %+v, want HDTV-1080p", f.Quality)
	}

	f, _ = Movie(arr.Engine{}, "Lantern.Harbor.2021.2160p.WEB-DL.DV.HDR10.H.265-QUAYSIDE", cond.Facts{}, Item{})
	if f.Source.Value != "web_dl" || !slices.Equal(f.HDR.Value, []string{"dolby_vision", "hdr10"}) {
		t.Errorf("source %q, hdr %v", f.Source.Value, f.HDR.Value)
	}
}

// TestLanguageAggregation follows EVL-029.
func TestLanguageAggregation(t *testing.T) {
	title := "Lantern.Harbor.2021.MULTI.1080p.BluRay.x264-QUAYSIDE"
	declared := cond.Facts{Languages: cond.Is([]string{"de"})}
	if f, _ := Movie(arr.Engine{}, title, declared, Item{}); !slices.Equal(f.Languages.Value, []string{"de"}) {
		t.Errorf("indexer languages did not win: %v", f.Languages.Value)
	}
	f, _ := Movie(arr.Engine{}, title, cond.Facts{}, Item{MultiLanguages: []string{"en", "fr"}})
	if !slices.Equal(f.Languages.Value, []string{"en", "fr"}) {
		t.Errorf("MULTI expansion = %v", f.Languages.Value)
	}
	f, _ = Movie(arr.Engine{}, "Lantern.Harbor.2021.1080p.BluRay.x264-QUAYSIDE", cond.Facts{}, Item{OriginalLanguage: "ja"})
	if !slices.Equal(f.Languages.Value, []string{"ja"}) || f.OriginalLanguage.Value != "ja" {
		t.Errorf("unknown language fallback = %v", f.Languages.Value)
	}
	f, _ = Movie(arr.Engine{}, "Lantern.Harbor.2021.FRENCH.1080p.BluRay.x264-QUAYSIDE", cond.Facts{}, Item{OriginalLanguage: "ja"})
	if !slices.Equal(f.Languages.Value, []string{"fr"}) {
		t.Errorf("parsed language = %v", f.Languages.Value)
	}
}

func TestUnparsableTitleKeepsOnlyKnownFacts(t *testing.T) {
	title := strings.Repeat("x", 5000)
	f, err := Movie(arr.Engine{}, title, cond.Facts{Size: cond.Is(int64(1))}, Item{})
	if err == nil {
		t.Fatal("oversized title parsed")
	}
	if f.Title != title || !f.Size.Known || f.ReleaseGroup.Known || f.Source.Known {
		t.Fatalf("facts after a parse error = %+v", f)
	}
}
