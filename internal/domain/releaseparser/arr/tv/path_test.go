package tv

import (
	"errors"
	"slices"
	"testing"
)

// Paths are invented for Bonnyread; none is copied from an upstream corpus.
func TestParsePath(t *testing.T) {
	for _, test := range []struct {
		path     string
		name     string
		title    string
		seasons  []int
		episodes []int
		absolute []int
	}{
		// The file name parses by itself.
		{path: `/srv/drop/Harbor.Signal.S02E05.1080p.WEB-DL.x264-QUAY.mkv`, name: "Harbor.Signal.S02E05.1080p.WEB-DL.x264-QUAY.mkv",
			title: "Harbor Signal", seasons: []int{2}, episodes: []int{5}},
		// A hashed file name falls back to the directory and file names joined.
		{path: `D:\drop\Harbor.Signal.S02E05.720p.HDTV.x264-QUAY\4f1c9a7e2b6d8053a1e7c4b9f02d6e8a1b3c5d7e.mkv`,
			name:  "Harbor.Signal.S02E05.720p.HDTV.x264-QUAY 4f1c9a7e2b6d8053a1e7c4b9f02d6e8a1b3c5d7e.mkv",
			title: "Harbor Signal", seasons: []int{2}, episodes: []int{5}},
		// Mixed separators split components.
		{path: `D:\drop\Harbor.Signal.S03E01.720p.HDTV.x264-QUAY/qwertyuiopas123.mkv`,
			name:  "Harbor.Signal.S03E01.720p.HDTV.x264-QUAY qwertyuiopas123.mkv",
			title: "Harbor Signal", seasons: []int{3}, episodes: []int{1}},
		// A numbered file selects its episode from a multi-episode directory.
		{path: `/srv/drop/Harbor.Signal.S01E04-06.720p.HDTV-QUAY/5.mkv`, name: "Harbor.Signal.S01E04-06.720p.HDTV-QUAY",
			title: "Harbor Signal", seasons: []int{1}, episodes: []int{5}},
		// A numbered file outside the directory's episodes is joined instead.
		{path: `/srv/drop/Harbor.Signal.S01E04.720p.HDTV-QUAY/77.mkv`, name: "Harbor.Signal.S01E04.720p.HDTV-QUAY 77.mkv",
			title: "Harbor Signal", seasons: []int{1}, episodes: []int{4}},
		// A bare episode file in a season folder.
		{path: `/tv/Harbor Signal/Season 3/07 Lantern Night.mkv`, name: "S3E07 Lantern Night.mkv",
			seasons: []int{3}, episodes: []int{7}},
		{path: `/tv/Harbor Signal/Season 2/E05-06 Two Tides.mkv`, name: "S2E05-E06 Two Tides.mkv",
			seasons: []int{2}, episodes: []int{5, 6}},
		// A season and episode separated by a space in the file name.
		{path: `/tv/Harbor Signal/Harbor Signal S04 09.mkv`, name: "Harbor Signal S04E09.mkv",
			title: "Harbor Signal", seasons: []int{4}, episodes: []int{9}},
		// A reversed file name is turned around.
		{path: `/srv/drop/Unrelated.Folder/YAUQ-462x.LD-BEW.p027.30E20S.langiS.robraH.mkv`,
			name:  "Harbor.Signal.S02E03.720p.WEB-DL.x264-QUAY.mkv",
			title: "Harbor Signal", seasons: []int{2}, episodes: []int{3}},
	} {
		t.Run(test.path, func(t *testing.T) {
			got, err := ParsePath(test.path)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != test.name || got.Title != test.title || !slices.Equal(got.Seasons, test.seasons) ||
				!slices.Equal(got.Episodes, nonNilInts(test.episodes)) || !slices.Equal(got.AbsoluteNumbers, nonNilInts(test.absolute)) {
				t.Fatalf("ParsePath() = %+v", got)
			}
		})
	}
}

func TestParsePathWithoutRelease(t *testing.T) {
	for _, path := range []string{
		`/srv/drop/`,
		`4f1c9a7e2b6d8053a1e7c4b9f02d6e8a1b3c5d7e.mkv`, // no directory: no fallback
		`C:\4f1c9a7e2b6d8053a1e7c4b9f02d6e8a1b3c5d7e.mkv`,
		`/srv/drop/Lantern Night/4f1c9a7e2b6d8053a1e7c4b9f02d6e8a1b3c5d7e.mkv`,
	} {
		if got, err := ParsePath(path); !errors.Is(err, ErrNotParsed) {
			t.Errorf("ParsePath(%q) = %+v, %v; want ErrNotParsed", path, got, err)
		}
	}
	if _, err := ParsePath(string([]byte{0xff})); !errors.Is(err, ErrInvalidTitle) {
		t.Errorf("invalid UTF-8: %v", err)
	}
}

func TestIntegerFollowsDotNet(t *testing.T) {
	for text, want := range map[string]bool{"12": true, " 12 ": true, "+12": true, "-3": true, "1a": false, "": false,
		"+-1": false, "4294967296": false, "١٢": false} {
		if _, ok := integer(text); ok != want {
			t.Errorf("integer(%q) = %v, want %v", text, ok, want)
		}
	}
}
