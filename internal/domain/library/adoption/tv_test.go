package libraryadoption

import (
	"slices"
	"testing"
)

func TestTVHints(t *testing.T) {
	nfo, err := ReadTVShowNFO([]byte(`<tvshow><title>Harbor Signal</title><premiered>2021-01-03</premiered>
<uniqueid type="imdb">tt1234567</uniqueid><uniqueid type="tvdb" default="true">101</uniqueid><tvdbid>101</tvdbid></tvshow>`))
	if err != nil || nfo.Title != "Harbor Signal" || nfo.Year != 2021 || !slices.Equal(nfo.IDs, []string{"tvdb:101", "imdb:tt1234567"}) {
		t.Fatalf("nfo = %+v %v", nfo, err)
	}
	if _, err := ReadTVShowNFO([]byte(`<movie><title>x</title></movie>`)); err == nil {
		t.Fatal("a movie NFO was read as a series")
	}
	plex := ReadTVPlexMatch([]byte("title: Harbor Signal\nyear: 2021\ntvdbid: 101\nguid: tmdb://55\n"))
	if plex.ID("tvdb") != "101" || plex.ID("tmdb") != "55" || plex.Year != 2021 {
		t.Fatalf("plexmatch = %+v", plex)
	}
	nfo.Merge(TVHints{IDs: []string{"tvdb:102"}})
	if !nfo.Conflict() {
		t.Fatal("two TVDB ids are a conflict")
	}
	if title, year := FolderTitle("Harbor Signal (2021)"); title != "Harbor Signal" || year != 2021 {
		t.Fatalf("folder = %q %d", title, year)
	}
}
