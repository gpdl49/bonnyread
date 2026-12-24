package movie

import (
	"reflect"
	"testing"
)

// Paths are invented for Bonnyread; none is copied from an upstream corpus.
func TestParsePath(t *testing.T) {
	for _, test := range []struct {
		path     string
		name     string
		title    string
		year     int
		group    string
		source   string
		rejected bool
	}{
		// The file name parses by itself.
		{path: `/films/Copper.Meadow.2016.1080p.BluRay.x264-REED.mkv`, name: "Copper.Meadow.2016.1080p.BluRay.x264-REED.mkv",
			title: "Copper Meadow", year: 2016, group: "REED", source: "bluray"},
		// Folder mode accepts a year-first file name.
		{path: `/films/drop/2016 Copper Meadow.mkv`, name: "2016 Copper Meadow.mkv", title: "Copper Meadow", year: 2016,
			source: "webdl"}, // Radarr reads .mkv as WEB-DL
		// A hashed file name falls back to the directory and file names
		// joined, and the group comes from the directory name.
		{path: `D:\films\Copper.Meadow.2016.720p.WEB-DL.H.264-REED\9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b7a6d5e4f.mkv`,
			name:  "Copper.Meadow.2016.720p.WEB-DL.H.264-REED 9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b7a6d5e4f.mkv",
			title: "Copper Meadow", year: 2016, group: "REED", source: "webdl"},
		// A repost tag ends the directory name but not the joined name, so
		// it stays the group.
		{path: `/films/Copper.Meadow.2016.720p.HDTV.x264-NZBGeek/zxcvbnmasdfg321.mkv`,
			name:  "Copper.Meadow.2016.720p.HDTV.x264-NZBGeek zxcvbnmasdfg321.mkv",
			title: "Copper Meadow", year: 2016, group: "NZBGeek", source: "hdtv"},
		{path: `/films/Copper.Meadow.2016.1080p.BluRay.x264/Backup_55555S01-02.mkv`,
			name:  "Copper.Meadow.2016.1080p.BluRay.x264 Backup_55555S01-02.mkv",
			title: "Copper Meadow", year: 2016, source: "bluray"},
		// Nothing parses: the last attempt is returned, rejected.
		{path: `/films/9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b/9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b7a6d5e4f.mkv`,
			name: "9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b.mkv", rejected: true},
		// Without a directory there is no fallback.
		{path: `C:\9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b7a6d5e4f.mkv`, name: "9b2e47c1d0a3f68e5b7c2d4a1f0e9c8b7a6d5e4f.mkv", rejected: true},
	} {
		t.Run(test.path, func(t *testing.T) {
			got, err := ParsePath(test.path)
			if err != nil {
				t.Fatal(err)
			}
			if got.Name != test.name || got.Title != test.title || got.Year != test.year || got.Attributes.Group != test.group ||
				got.Attributes.Source != test.source || got.Rejected != test.rejected {
				t.Fatalf("ParsePath() = %+v", got)
			}
		})
	}
}

func TestParseRejectsYearFirstOutsideFolderMode(t *testing.T) {
	got, err := Parse("2016 Copper Meadow.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Rejected || got.Title != "Copper Meadow" {
		t.Fatalf("Parse() = %+v", got)
	}
}

func TestParsePathInvalid(t *testing.T) {
	if _, err := ParsePath(string([]byte{0xff})); err != ErrInvalidTitle {
		t.Fatalf("invalid UTF-8: %v", err)
	}
	if got, err := ParsePath(`/films/drop/`); err != nil || !got.Rejected {
		t.Fatalf("directory path = %+v, %v", got, err)
	}
}

// ParseFolder accepts a year-first name that Parse rejects, and otherwise
// parses like Parse.
func TestParseFolder(t *testing.T) {
	got, err := ParseFolder("2016 Copper Meadow")
	if err != nil {
		t.Fatal(err)
	}
	if got.Rejected || got.Title != "Copper Meadow" || got.Year != 2016 {
		t.Fatalf("year-first ParseFolder() = %+v", got)
	}
	const title = "Copper.Meadow.2016.720p.WEB-DL-REED"
	folder, err := ParseFolder(title)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Parse(title)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(folder, plain) {
		t.Fatalf("ParseFolder() = %+v, Parse() = %+v", folder, plain)
	}
	if _, err := ParseFolder(string([]byte{0xff})); err != ErrInvalidTitle {
		t.Fatalf("invalid UTF-8: %v", err)
	}
}
