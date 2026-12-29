package contracttest

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
)

func TestEngineContract(t *testing.T) {
	for _, implementation := range []struct {
		name   string
		engine releaseparser.Engine
	}{
		{"Arr", arr.Engine{}},
	} {
		t.Run(implementation.name, func(t *testing.T) {
			testCorpusContract(t, implementation.engine)
			testTVMatchContract(t, implementation.engine)
			testInputContract(t, implementation.engine)
		})
	}
}

func testCorpusContract(t *testing.T, engine releaseparser.Engine) {
	t.Helper()
	provenance := loadFixture(t, "provenance.json", func(file *os.File) (releaseparser.Provenance, error) {
		return releaseparser.LoadProvenance(file)
	})
	project := Projection{Engine: engine}
	for _, fixture := range []struct {
		name  string
		parse releaseparser.ParseFunc
	}{
		{"movie", project.MovieFacts},
		{"tv", project.TVFacts},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			corpus := loadFixture(t, fixture.name+".json", func(file *os.File) (releaseparser.Corpus, error) {
				return releaseparser.LoadCorpus(file, provenance)
			})
			report := releaseparser.Evaluate(corpus, fixture.parse)
			if !report.Conforms() {
				for _, finding := range report.Findings {
					t.Errorf("%s %s: %s (want %s, got %s)", finding.CaseID, finding.Axis, finding.Result, finding.Want, finding.Got)
				}
			}
		})
	}
}

func testTVMatchContract(t *testing.T, engine releaseparser.Engine) {
	t.Helper()
	const title = "Harbor Signal"
	if !engine.MatchTVSingleEpisode("Harbor.Signal.S02E05.1080p.WEB-DL-QUAY", title, 2, 5) ||
		engine.MatchTVSingleEpisode("Harbor.Signal.S02E05E06.1080p.WEB-DL-QUAY", title, 2, 5) {
		t.Error("single-episode gate accepted the wrong coordinate")
	}
	const episode = "Harbor.Signal.2023.04.01.720p.HDTV-QUAY"
	if offset, ok := engine.MatchTVDailyEpisode(episode, title, "2023-04-01"); !ok || offset != len("Harbor.Signal.") {
		t.Errorf("daily match = (%d, %t)", offset, ok)
	}
	const pack = "Harbor.Signal.S02.COMPLETE.1080p.WEB-DL-QUAY"
	if coverage, offset, ok := engine.MatchTVCoverage(pack, title); !ok ||
		coverage.Season != 2 || !coverage.FullSeason || coverage.Episodes != nil || offset != len("Harbor.Signal.") {
		t.Errorf("pack match = (%+v, %d, %t)", coverage, offset, ok)
	}
}

func testInputContract(t *testing.T, engine releaseparser.Engine) {
	t.Helper()
	for _, title := range []string{"\xff", strings.Repeat("x", 4097)} {
		if _, err := engine.ParseMovie(title); !errors.Is(err, releaseparser.ErrInvalidMovieTitle) {
			t.Errorf("malformed movie error = %v", err)
		}
		if _, err := engine.ParseTV(title); !errors.Is(err, releaseparser.ErrInvalidTVTitle) {
			t.Errorf("malformed TV error = %v", err)
		}
	}
	// Seeds from the TV fuzz lane exercise ordinary, anime, daily and pack
	// numbering without relying on implementation internals.
	for _, title := range []string{
		"Harbor.Signal.S02E05.1080p.WEB-DL.x264-QUAY",
		"[Tidepool] Kite Runners - 07 [1080p][0A1B2C3D].mkv",
		"Evening.Ledger.2021.03.14.Part.2.720p.HDTV-INK",
		"Harbor.Signal.S01-S03.1080p.BluRay-QUAY",
	} {
		parsed, err := engine.ParseTV(title)
		if err != nil || !slices.IsSorted(parsed.Seasons) || !slices.IsSorted(parsed.Episodes) || !slices.IsSorted(parsed.AbsoluteNumbers) {
			t.Errorf("%q: unexpected TV numbering %+v, %v", title, parsed, err)
		}
	}
}
