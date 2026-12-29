package contracttest

import (
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"testing"
)

// A path entry is parsed by movie.ParsePath: a hashed file name falls back to
// the directory name joined with it.
func TestMovieFactsPathEntry(t *testing.T) {
	const path = `D:\films\Copper.Meadow.2016.720p.WEB-DL.H.264-REED\9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b7a6d5e4f.mkv`
	facts, err := projection.MovieFacts(path, releaseparser.Hints{SearchKind: "movie", Entry: releaseparser.EntryPath})
	if err != nil {
		t.Fatal(err)
	}
	for axis, want := range map[string]string{"title": `"Copper Meadow"`, "year": "2016", "rejected": "false"} {
		if got := string(facts.Structure[axis]); got != want {
			t.Errorf("%s = %s, want %s", axis, got, want)
		}
	}
	for axis, want := range map[string]string{"group": `"REED"`, "source": `"webdl"`, "resolution": "720"} {
		if got := string(facts.Attributes[axis]); got != want {
			t.Errorf("%s = %s, want %s", axis, got, want)
		}
	}
}

// A folder entry is parsed by movie.ParseFolder, which accepts a year-first
// name that a title entry rejects.
func TestMovieFactsFolderEntry(t *testing.T) {
	const name = "2016 Copper Meadow 720p WEB-DL"
	facts, err := projection.MovieFacts(name, releaseparser.Hints{SearchKind: "movie", Entry: releaseparser.EntryFolder})
	if err != nil {
		t.Fatal(err)
	}
	for axis, want := range map[string]string{"title": `"Copper Meadow"`, "year": "2016", "rejected": "false"} {
		if got := string(facts.Structure[axis]); got != want {
			t.Errorf("folder %s = %s, want %s", axis, got, want)
		}
	}
	facts, err = projection.MovieFacts(name, releaseparser.Hints{SearchKind: "movie"})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(facts.Structure["rejected"]); got != "true" {
		t.Errorf("title entry rejected = %s, want true", got)
	}
}
