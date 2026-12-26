package mappings

import (
	"errors"
	"testing"
)

// The fixtures are synthetic records in each upstream format; no upstream
// rows are committed.

func TestParseScene(t *testing.T) {
	data := []byte(`{
	  "mappings": [
	    {"tvdb_id": 900001, "title": "Kaiju Gakuen", "search_term": "Kaiju Gakuen", "season": -1},
	    {"tvdb_id": 900001, "title": "Kaiju Academy 2nd Season", "parse_term": "kaijuacademy2ndseason", "season": 1, "scene_season": 2, "search_mode": "title"},
	    {"tvdb_id": 0, "title": "No id"},
	    {"tvdb_id": 900002, "title": "!!!"},
	    {"tvdb_id": 900002, "title": "Bad mode", "search_mode": "id"},
	    {"tvdb_id": "x", "title": "Bad type"}
	  ],
	  "daily": [900010, 900010, 900005, -1]
	}`)
	got, err := Parse(FormatScene, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Scene.Mappings) != 2 || got.Skipped != 5 {
		t.Fatalf("mappings=%d skipped=%d", len(got.Scene.Mappings), got.Skipped)
	}
	first := got.Scene.Mappings[0]
	if first.ParseTerm != "kaijugakuen" || first.Season != nil {
		t.Fatalf("first = %+v", first)
	}
	second := got.Scene.Mappings[1]
	if *second.Season != 1 || *second.SceneSeason != 2 || second.SearchMode != SearchModeTitle {
		t.Fatalf("second = %+v", second)
	}
	if len(got.Scene.Daily) != 2 || got.Scene.Daily[0] != 900005 || got.Scene.Daily[1] != 900010 {
		t.Fatalf("daily = %v", got.Scene.Daily)
	}
	for _, bad := range []string{`[]`, `{}`, `not json`} {
		if _, err := Parse(FormatScene, []byte(bad)); !errors.Is(err, ErrFormat) {
			t.Errorf("Parse(%s) = %v", bad, err)
		}
	}
}

func TestParseFribb(t *testing.T) {
	data := []byte(`[ {
	  "type": "TV", "anidb_id": 101, "anilist_id": 201, "mal_id": 301, "imdb_id": ["tt0000001"],
	  "themoviedb_id": {"tv": 401}, "tvdb_id": 900001, "season": {"tvdb": 1, "tmdb": 1}
	}, {
	  "type": "MOVIE", "anidb_id": 102, "themoviedb_id": {"movie": 402}
	}, {
	  "type": "TV", "anidb_id": 103, "themoviedb_id": 403
	}, {
	  "type": "OVA", "anidb_id": 104
	}, {
	  "type": "TV", "mal_id": "oops", "tvdb_id": 900002
	} ]`)
	got, err := Parse(FormatFribb, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Anime) != 3 || got.Skipped != 2 {
		t.Fatalf("anime=%d skipped=%d", len(got.Anime), got.Skipped)
	}
	a := got.Anime[0]
	if *a.AniDB != 101 || *a.AniList != 201 || *a.MAL != 301 || *a.TVDBID != 900001 || *a.TVDBSeason != 1 || *a.TMDB != 401 || a.TMDBKind != "tv" {
		t.Fatalf("first = %+v", a)
	}
	if got.Anime[1].TMDBKind != "movie" || *got.Anime[1].TMDB != 402 || got.Anime[1].TVDBID != nil {
		t.Fatalf("movie = %+v", got.Anime[1])
	}
	if got.Anime[2].TMDBKind != "tv" || *got.Anime[2].TMDB != 403 {
		t.Fatalf("bare tmdb = %+v", got.Anime[2])
	}
	if _, err := Parse(FormatFribb, []byte(`{"a":1}`)); !errors.Is(err, ErrFormat) {
		t.Fatalf("object = %v", err)
	}
	if _, err := Parse(FormatFribb, []byte(`[{"anidb_id": 1,`)); !errors.Is(err, ErrFormat) {
		t.Fatalf("truncated = %v", err)
	}
}

func TestParseAnimeListXML(t *testing.T) {
	data := []byte(`<?xml version="1.0" encoding="utf-8"?>
<anime-list>
  <anime anidbid="101" tvdbid="900001" defaulttvdbseason="1" tmdbtv="401" tmdbseason="1">
    <name>Kaiju Gakuen</name>
    <mapping-list><mapping anidbseason="1" tvdbseason="0">;1-0;</mapping></mapping-list>
  </anime>
  <anime anidbid="102" tvdbid="900001" defaulttvdbseason="a" episodeoffset="12"><name>Kaiju Gakuen Absolute</name></anime>
  <anime anidbid="103" tvdbid="movie" tmdbid="402" imdbid="tt0000002"><name>Kaiju Movie</name></anime>
  <anime anidbid="104" tvdbid="unknown"><name>Unmapped</name></anime>
</anime-list>`)
	got, err := Parse(FormatXML, data)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Anime) != 3 || got.Skipped != 1 {
		t.Fatalf("anime=%d skipped=%d", len(got.Anime), got.Skipped)
	}
	if a := got.Anime[0]; *a.AniDB != 101 || *a.TVDBID != 900001 || *a.TVDBSeason != 1 || *a.TMDB != 401 || a.TMDBKind != "tv" {
		t.Fatalf("first = %+v", a)
	}
	if a := got.Anime[1]; a.TVDBSeason != nil || *a.EpisodeOffset != 12 {
		t.Fatalf("absolute = %+v", a)
	}
	if a := got.Anime[2]; a.TVDBID != nil || *a.TMDB != 402 || a.TMDBKind != "movie" {
		t.Fatalf("movie = %+v", a)
	}
	if _, err := Parse(FormatXML, []byte(`<other/>`)); !errors.Is(err, ErrFormat) {
		t.Fatalf("no root = %v", err)
	}
	if _, err := Parse(FormatXML, []byte(`<anime-list><anime`)); !errors.Is(err, ErrFormat) {
		t.Fatalf("truncated = %v", err)
	}
}

func TestParseTerm(t *testing.T) {
	for in, want := range map[string]string{"Kaiju Academy: 2nd Season!": "kaijuacademy2ndseason", "Ça Va": "çava", "...": ""} {
		if got := ParseTerm(in); got != want {
			t.Errorf("ParseTerm(%q) = %q, want %q", in, got, want)
		}
	}
}
