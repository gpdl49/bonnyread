package metadatawriter

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	movie = Item{Type: ItemMovie, Title: "Harbor & <Light>", OriginalTitle: "Le Port", Year: 2024, Date: "2024-03-02",
		Folder: "Harbor (2024)", IDs: IDs{TMDB: "11", IMDB: "tt0000011"}}
	series  = Item{Type: ItemSeries, Title: "Harbor Signal", Year: 2021, Folder: "shows/signal", IDs: IDs{TMDB: "22", TVDB: "101"}}
	episode = Item{Type: ItemEpisode, Title: "Low Tide", Show: "Harbor Signal", Season: 0, Episode: 2, Date: "2021-01-10",
		IDs: IDs{TVDB: "302"}}
)

const header = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

func content(t *testing.T, specs []ExtraSpec) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, spec := range specs {
		reader, err := spec.Content()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		out[spec.RelPath] = string(raw)
	}
	return out
}

func everything(t *testing.T) map[string]string {
	t.Helper()
	ctx, file := t.Context(), MediaFile{Path: "Harbor (2024)/Harbor (2024).mkv"}
	tv := MediaFile{Path: "shows/signal/S00E02.mkv"}
	var specs []ExtraSpec
	for _, writer := range All() {
		specs = append(specs, writer.ForItem(ctx, movie, []MediaFile{file})...)
		specs = append(specs, writer.ForFile(ctx, file, []Item{movie})...)
		specs = append(specs, writer.ForItem(ctx, series, []MediaFile{tv})...)
		specs = append(specs, writer.ForFile(ctx, tv, []Item{episode})...)
	}
	return content(t, specs)
}

func TestGoldenContent(t *testing.T) {
	want := map[string]string{
		"Harbor (2024)/Harbor (2024).nfo": header + `<movie>
  <title>Harbor &amp; &lt;Light&gt;</title>
  <originaltitle>Le Port</originaltitle>
  <year>2024</year>
  <premiered>2024-03-02</premiered>
  <uniqueid type="tmdb" default="true">11</uniqueid>
  <uniqueid type="imdb">tt0000011</uniqueid>
</movie>
`,
		"shows/signal/tvshow.nfo": header + `<tvshow>
  <title>Harbor Signal</title>
  <year>2021</year>
  <uniqueid type="tvdb" default="true">101</uniqueid>
  <uniqueid type="tmdb">22</uniqueid>
</tvshow>
`,
		"shows/signal/S00E02.nfo": header + `<episodedetails>
  <title>Low Tide</title>
  <showtitle>Harbor Signal</showtitle>
  <season>0</season>
  <episode>2</episode>
  <aired>2021-01-10</aired>
  <uniqueid type="tvdb" default="true">302</uniqueid>
</episodedetails>
`,
		"Harbor (2024)/.plexmatch": "title: Harbor & <Light>\nyear: 2024\ntmdbid: 11\nimdbid: tt0000011\n",
		"shows/signal/.plexmatch":  "title: Harbor Signal\nyear: 2021\ntmdbid: 22\ntvdbid: 101\n",
	}
	got := everything(t)
	if len(got) != len(want) {
		t.Errorf("sidecars = %v", got)
	}
	for path, body := range want {
		if got[path] != body {
			t.Errorf("%s = %q, want %q", path, got[path], body)
		}
	}
}

// Descriptions, ratings, genres and artwork are limited by source terms
// (08-metadata.md MET-066) and must never be written.
func TestNoDescriptionsRatingsOrImages(t *testing.T) {
	for path, body := range everything(t) {
		for _, banned := range []string{"<plot", "<outline", "<overview", "<tagline", "<rating", "<mpaa", "<certification",
			"<genre", "<thumb", "<fanart", "<art", "poster", "summary:", ".jpg"} {
			if strings.Contains(strings.ToLower(body), banned) {
				t.Errorf("%s contains %q", path, banned)
			}
		}
	}
}

func TestNoFolderSidecarWithoutOwnFolder(t *testing.T) {
	for _, folder := range []string{"", "."} {
		item := movie
		item.Folder = folder
		if specs := (Plex{}).ForItem(t.Context(), item, nil); len(specs) != 0 {
			t.Errorf("folder %q: %v", folder, specs)
		}
	}
}

func TestWrite(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	path := filepath.Join(dir, "a.nfo")
	first, second := spec("a.nfo", []byte("first")), spec("a.nfo", []byte("second"))
	write := func(extra ExtraSpec, owned []byte, want Outcome, body string) {
		t.Helper()
		got, err := Write(root, extra, owned)
		if err != nil || got != want {
			t.Fatalf("Write = %v, %v, want %v", got, err, want)
		}
		if raw, err := os.ReadFile(path); err != nil || string(raw) != body {
			t.Fatalf("content = %q, %v, want %q", raw, err, body)
		}
	}
	write(first, nil, Written, "first")
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	write(first, first.Hash, Unchanged, "first")
	if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(old) {
		t.Fatalf("an unchanged sidecar was rewritten: %v", err)
	}
	write(second, nil, Unmanaged, "first")
	write(second, first.Hash, Written, "second")
	// An edit makes the file someone else's.
	if err := os.WriteFile(path, []byte("edited"), 0o644); err != nil {
		t.Fatal(err)
	}
	write(first, second.Hash, Unmanaged, "edited")
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("temporary files remain: %v, %v", entries, err)
	}
	if _, err := Write(root, spec("../a.nfo", nil), nil); err == nil {
		t.Fatal("wrote outside the root")
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err == nil {
		if _, err := Write(root, spec("link/a.nfo", nil), nil); err == nil {
			t.Fatal("wrote through a linked directory")
		}
	}
}
