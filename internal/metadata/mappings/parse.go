package mappings

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Dataset formats (MappingDataset.format).
const (
	FormatScene = "scene_mappings"
	FormatFribb = "anime_lists_fribb"
	FormatXML   = "anime_list_xml"
)

// ErrFormat reports a file that is not a dataset of its format.
var ErrFormat = errors.New("mapping dataset file is malformed")

// Search modes of a scene mapping (MET-025).
const (
	SearchModeTitle      = "title"
	SearchModeSearchTerm = "search_term"
	SearchModeBoth       = "both"
)

// SceneRecord is one record of the scene-mapping dataset, in the shape of
// Sonarr's SceneMapping (MET-025). A season of -1 or null applies to every
// season.
type SceneRecord struct {
	TVDBID      int64  `json:"tvdb_id"`
	Title       string `json:"title"`
	ParseTerm   string `json:"parse_term,omitempty"`
	SearchTerm  string `json:"search_term,omitempty"`
	Season      *int   `json:"season,omitempty"`
	SceneSeason *int   `json:"scene_season,omitempty"`
	FilterRegex string `json:"filter_regex,omitempty"`
	SearchMode  string `json:"search_mode,omitempty"`
}

// SceneDataset is the scene-mapping file: {"mappings": [...], "daily": [...]}.
type SceneDataset struct {
	Mappings []SceneRecord `json:"mappings"`
	Daily    []int64       `json:"daily"`
}

// AnimeRecord is one anime id mapping (MET-027).
type AnimeRecord struct {
	TVDBID        *int64
	TVDBSeason    *int
	EpisodeOffset *int
	AniDB         *int64
	MAL           *int64
	AniList       *int64
	TMDB          *int64
	TMDBKind      string // "tv" or "movie" when TMDB is set
}

// Parsed is a parsed dataset file. Skipped counts records that failed
// validation and were left out.
type Parsed struct {
	Scene   SceneDataset
	Anime   []AnimeRecord
	Skipped int
}

// Records is the number of stored records.
func (p Parsed) Records() int { return len(p.Scene.Mappings) + len(p.Anime) }

// Parse decodes a dataset file of the given format.
func Parse(format string, data []byte) (Parsed, error) {
	switch format {
	case FormatScene:
		return parseScene(data)
	case FormatFribb:
		return parseFribb(data)
	case FormatXML:
		return parseAnimeListXML(data)
	}
	return Parsed{}, fmt.Errorf("%w: unknown format %q", ErrFormat, format)
}

// ParseTerm is the clean form of a title used to match release names: its
// letters and digits, lower-cased.
func ParseTerm(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(title) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Field bounds for scene records.
const (
	maxTitleLen  = 300
	maxRegexLen  = 500
	maxSeason    = 10000
	maxDailyList = 100000
)

// NormalizeScene validates a scene record and fills its defaults. It reports
// whether the record is usable.
func NormalizeScene(r SceneRecord) (SceneRecord, bool) {
	r.Title = strings.TrimSpace(r.Title)
	r.SearchTerm = strings.TrimSpace(r.SearchTerm)
	r.ParseTerm = ParseTerm(r.ParseTerm)
	if r.ParseTerm == "" {
		r.ParseTerm = ParseTerm(r.Title)
	}
	if r.Season != nil && *r.Season == -1 {
		r.Season = nil
	}
	if r.SceneSeason != nil && *r.SceneSeason == -1 {
		r.SceneSeason = nil
	}
	validSeason := func(s *int) bool { return s == nil || (*s >= 0 && *s <= maxSeason) }
	switch {
	case r.TVDBID <= 0, r.Title == "", r.ParseTerm == "", len(r.Title) > maxTitleLen, len(r.SearchTerm) > maxTitleLen,
		len(r.FilterRegex) > maxRegexLen, !validSeason(r.Season), !validSeason(r.SceneSeason):
		return r, false
	}
	switch r.SearchMode {
	case "", SearchModeTitle, SearchModeSearchTerm, SearchModeBoth:
	default:
		return r, false
	}
	return r, true
}

func parseScene(data []byte) (Parsed, error) {
	var raw struct {
		Mappings []json.RawMessage `json:"mappings"`
		Daily    []json.RawMessage `json:"daily"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return Parsed{}, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	if raw.Mappings == nil && raw.Daily == nil {
		return Parsed{}, fmt.Errorf("%w: neither mappings nor daily present", ErrFormat)
	}
	var out Parsed
	for _, item := range raw.Mappings {
		var r SceneRecord
		if err := json.Unmarshal(item, &r); err != nil {
			out.Skipped++
			continue
		}
		r, ok := NormalizeScene(r)
		if !ok {
			out.Skipped++
			continue
		}
		out.Scene.Mappings = append(out.Scene.Mappings, r)
	}
	if len(raw.Daily) > maxDailyList {
		return Parsed{}, fmt.Errorf("%w: daily list too long", ErrFormat)
	}
	for _, item := range raw.Daily {
		var id int64
		if err := json.Unmarshal(item, &id); err != nil || id <= 0 {
			out.Skipped++
			continue
		}
		out.Scene.Daily = append(out.Scene.Daily, id)
	}
	slices.Sort(out.Scene.Daily)
	out.Scene.Daily = slices.Compact(out.Scene.Daily)
	return out, nil
}

func positive64(v *int64) *int64 {
	if v == nil || *v <= 0 {
		return nil
	}
	return v
}

func usableAnime(r AnimeRecord) bool {
	return (r.AniDB != nil || r.MAL != nil || r.AniList != nil) && (r.TVDBID != nil || r.TMDB != nil)
}

// parseFribb reads Fribb anime-lists (anime-list-full.json or mini): a JSON
// array of objects with anidb_id, mal_id, anilist_id, tvdb_id,
// themoviedb_id (a number, or {"tv": n} / {"movie": n}) and season.tvdb.
func parseFribb(data []byte) (Parsed, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('[') {
		return Parsed{}, fmt.Errorf("%w: expected a JSON array", ErrFormat)
	}
	var out Parsed
	for dec.More() {
		var raw struct {
			AniDB   *int64          `json:"anidb_id"`
			MAL     *int64          `json:"mal_id"`
			AniList *int64          `json:"anilist_id"`
			TVDB    *int64          `json:"tvdb_id"`
			TMDB    json.RawMessage `json:"themoviedb_id"`
			Season  *struct {
				TVDB *int `json:"tvdb"`
			} `json:"season"`
		}
		if err := dec.Decode(&raw); err != nil {
			var syntax *json.SyntaxError
			if errors.As(err, &syntax) || errors.Is(err, io.ErrUnexpectedEOF) {
				return Parsed{}, fmt.Errorf("%w: %v", ErrFormat, err)
			}
			out.Skipped++ // a field of an unexpected type
			continue
		}
		r := AnimeRecord{AniDB: positive64(raw.AniDB), MAL: positive64(raw.MAL), AniList: positive64(raw.AniList), TVDBID: positive64(raw.TVDB)}
		if raw.Season != nil && raw.Season.TVDB != nil && *raw.Season.TVDB >= 0 && r.TVDBID != nil {
			r.TVDBSeason = raw.Season.TVDB
		}
		r.TMDB, r.TMDBKind = fribbTMDB(raw.TMDB)
		if !usableAnime(r) {
			out.Skipped++
			continue
		}
		out.Anime = append(out.Anime, r)
	}
	if _, err := dec.Token(); err != nil {
		return Parsed{}, fmt.Errorf("%w: %v", ErrFormat, err)
	}
	return out, nil
}

func fribbTMDB(raw json.RawMessage) (*int64, string) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, ""
	}
	var plain int64
	if json.Unmarshal(raw, &plain) == nil {
		// A bare number is a TV id in older list versions.
		if id := positive64(&plain); id != nil {
			return id, "tv"
		}
		return nil, ""
	}
	var keyed struct {
		TV    *int64 `json:"tv"`
		Movie *int64 `json:"movie"`
	}
	if json.Unmarshal(raw, &keyed) != nil {
		return nil, ""
	}
	if id := positive64(keyed.TV); id != nil {
		return id, "tv"
	}
	if id := positive64(keyed.Movie); id != nil {
		return id, "movie"
	}
	return nil, ""
}

// parseAnimeListXML reads Anime-Lists anime-list.xml: <anime anidbid
// tvdbid defaulttvdbseason episodeoffset tmdbtv tmdbid> elements. tvdbid
// may be a word (movie, OVA, unknown) and defaulttvdbseason "a" (absolute);
// both then stay null.
func parseAnimeListXML(data []byte) (Parsed, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out Parsed
	root := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Parsed{}, fmt.Errorf("%w: %v", ErrFormat, err)
		}
		start, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if start.Name.Local == "anime-list" {
			root = true
			continue
		}
		if start.Name.Local != "anime" || !root {
			continue
		}
		attrs := map[string]string{}
		for _, a := range start.Attr {
			attrs[a.Name.Local] = strings.TrimSpace(a.Value)
		}
		if err := dec.Skip(); err != nil {
			return Parsed{}, fmt.Errorf("%w: %v", ErrFormat, err)
		}
		r := AnimeRecord{AniDB: id64(attrs["anidbid"]), TVDBID: id64(attrs["tvdbid"])}
		if r.TVDBID != nil {
			r.TVDBSeason = nonNegative(attrs["defaulttvdbseason"])
			if offset, err := strconv.Atoi(attrs["episodeoffset"]); err == nil {
				r.EpisodeOffset = &offset
			}
		}
		if tv := id64(attrs["tmdbtv"]); tv != nil {
			r.TMDB, r.TMDBKind = tv, "tv"
		} else if movie := id64(attrs["tmdbid"]); movie != nil {
			r.TMDB, r.TMDBKind = movie, "movie"
		}
		if !usableAnime(r) {
			out.Skipped++
			continue
		}
		out.Anime = append(out.Anime, r)
	}
	if !root {
		return Parsed{}, fmt.Errorf("%w: no anime-list element", ErrFormat)
	}
	return out, nil
}

func id64(s string) *int64 {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return nil
	}
	return positive64(&v)
}

func nonNegative(s string) *int {
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return nil
	}
	return &v
}
