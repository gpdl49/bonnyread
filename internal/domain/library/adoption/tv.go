package libraryadoption

import (
	"encoding/xml"
	"strconv"
	"strings"
)

// TVHints are the series identity an existing TV folder declares in its
// metadata: a Kodi tvshow.nfo or a Plex .plexmatch (IMP-084 item 2).
type TVHints struct {
	Title string
	Year  int
	// IDs are normalized "tvdb:<n>", "tmdb:<n>" and "imdb:tt<n>" values,
	// the declared default first.
	IDs []string
}

// TVExternalID normalizes the namespaces recognized for TV series.
func TVExternalID(value string) string {
	kind, rest, ok := strings.Cut(strings.ToLower(strings.TrimSpace(value)), ":")
	if !ok {
		return ""
	}
	if kind == "tvdb" {
		number, err := strconv.ParseUint(strings.TrimSpace(rest), 10, 32)
		if err == nil && number != 0 {
			return "tvdb:" + strconv.FormatUint(number, 10)
		}
		return ""
	}
	return ExternalID(value)
}

func (hints *TVHints) add(id string) {
	if id == "" {
		return
	}
	for _, known := range hints.IDs {
		if known == id {
			return
		}
	}
	hints.IDs = append(hints.IDs, id)
}

// Merge fills what hints lacks from other.
func (hints *TVHints) Merge(other TVHints) {
	if hints.Title == "" {
		hints.Title = other.Title
	}
	if hints.Year == 0 {
		hints.Year = other.Year
	}
	for _, id := range other.IDs {
		hints.add(id)
	}
}

// Conflict reports two different ids of one provider.
func (hints TVHints) Conflict() bool {
	return metadata{ids: hints.IDs}.conflict()
}

// ID returns the hint's id of a provider ("tvdb", "tmdb", "imdb") or "".
func (hints TVHints) ID(provider string) string {
	for _, id := range hints.IDs {
		if kind, value, _ := strings.Cut(id, ":"); kind == provider {
			return value
		}
	}
	return ""
}

// ReadTVShowNFO reads a Kodi tvshow.nfo: the title, year (or premiered
// date) and <uniqueid> values, plus the legacy <tvdbid>/<imdb_id> tags.
func ReadTVShowNFO(data []byte) (TVHints, error) {
	var nfo struct {
		XMLName   xml.Name `xml:"tvshow"`
		Title     string   `xml:"title"`
		Year      string   `xml:"year"`
		Premiered string   `xml:"premiered"`
		TVDB      string   `xml:"tvdbid"`
		IMDb      string   `xml:"imdb_id"`
		IDs       []struct {
			Type    string `xml:"type,attr"`
			Default bool   `xml:"default,attr"`
			Value   string `xml:",chardata"`
		} `xml:"uniqueid"`
	}
	if err := xml.Unmarshal(data, &nfo); err != nil {
		return TVHints{}, err
	}
	year, _ := strconv.Atoi(strings.TrimSpace(nfo.Year))
	if year == 0 && len(strings.TrimSpace(nfo.Premiered)) >= 4 {
		year, _ = strconv.Atoi(strings.TrimSpace(nfo.Premiered)[:4])
	}
	hints := TVHints{Title: strings.TrimSpace(nfo.Title), Year: movieYear(year)}
	for _, preferred := range []bool{true, false} {
		for _, entry := range nfo.IDs {
			if entry.Default == preferred {
				hints.add(TVExternalID(entry.Type + ":" + entry.Value))
			}
		}
	}
	hints.add(TVExternalID("tvdb:" + nfo.TVDB))
	hints.add(TVExternalID("imdb:" + strings.TrimSpace(nfo.IMDb)))
	return hints, nil
}

// ReadTVPlexMatch reads a series .plexmatch file.
func ReadTVPlexMatch(data []byte) TVHints {
	var hints TVHints
	for line := range strings.Lines(string(data)) {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "title":
			hints.Title = value
		case "year":
			year, _ := strconv.Atoi(value)
			hints.Year = movieYear(year)
		case "tvdbid":
			hints.add(TVExternalID("tvdb:" + value))
		case "tmdbid":
			hints.add(TVExternalID("tmdb:" + value))
		case "imdbid":
			value = strings.ToLower(value)
			if !strings.HasPrefix(value, "tt") {
				value = "tt" + value
			}
			hints.add(TVExternalID("imdb:" + value))
		case "guid":
			if provider, id, ok := strings.Cut(value, "://"); ok {
				hints.add(TVExternalID(provider + ":" + id))
			}
		}
	}
	return hints
}

// FolderTitle parses a series folder name such as "Harbor Signal (2021)"
// into a title and year (0 when absent).
func FolderTitle(name string) (string, int) {
	return filenameTitle(name)
}
