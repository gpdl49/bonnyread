package libraryadoption

import (
	"encoding/xml"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	yearPattern = regexp.MustCompile(`(?i)(?:^|[ ._([])((?:18[89]|19[0-9]|20[0-9]|210)[0-9])(?:$|[ ._)\]-])`)
	slotPattern = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(480p|720p|1080p|2160p|4k)(?:$|[^a-z0-9])`)
	imdbPattern = regexp.MustCompile(`^tt[0-9]{7,12}$`)
	separators  = strings.NewReplacer(".", " ", "_", " ")
)

func filenameTitle(stem string) (string, int) {
	parts := yearPattern.FindStringSubmatchIndex(stem)
	if len(parts) == 0 {
		return strings.Join(strings.Fields(separators.Replace(stem)), " "), 0
	}
	year, _ := strconv.Atoi(stem[parts[2]:parts[3]])
	title := strings.TrimSpace(separators.Replace(stem[:parts[0]]))
	return title, year
}

func defaultSlot(name string) string {
	result := slotPattern.FindStringSubmatch(name)
	if len(result) == 0 {
		return "1080p"
	}
	if strings.EqualFold(result[1], "4k") {
		return "2160p"
	}
	return strings.ToLower(result[1])
}

func ValidSlot(slot string) bool {
	switch slot {
	case "480p", "720p", "1080p", "2160p":
		return true
	default:
		return false
	}
}

// ExternalID normalizes the namespaces recognized by the movie catalog.
func ExternalID(value string) string {
	kind, value, ok := strings.Cut(strings.ToLower(strings.TrimSpace(value)), ":")
	if !ok {
		return ""
	}
	value = strings.TrimSpace(value)
	switch kind {
	case "imdb":
		if imdbPattern.MatchString(value) {
			return kind + ":" + value
		}
	case "tmdb":
		number, err := strconv.ParseUint(value, 10, 32)
		if err == nil && number != 0 {
			return kind + ":" + strconv.FormatUint(number, 10)
		}
	}
	return ""
}

type metadata struct {
	title string
	year  int
	ids   []string
}

func (meta *metadata) merge(other metadata) {
	if meta.title == "" {
		meta.title = other.title
	}
	if meta.year == 0 {
		meta.year = other.year
	}
	for _, id := range other.ids {
		if !slices.Contains(meta.ids, id) {
			meta.ids = append(meta.ids, id)
		}
	}
}

func (meta metadata) conflict() bool {
	providers := make(map[string]bool)
	for _, id := range meta.ids {
		kind, _, _ := strings.Cut(id, ":")
		if providers[kind] {
			return true
		}
		providers[kind] = true
	}
	return false
}

func readNFO(data []byte) (metadata, error) {
	var nfo struct {
		XMLName xml.Name `xml:"movie"`
		Title   string   `xml:"title"`
		Year    string   `xml:"year"`
		IDs     []struct {
			Type    string `xml:"type,attr"`
			Default bool   `xml:"default,attr"`
			Value   string `xml:",chardata"`
		} `xml:"uniqueid"`
	}
	if err := xml.Unmarshal(data, &nfo); err != nil {
		return metadata{}, err
	}
	year, _ := strconv.Atoi(strings.TrimSpace(nfo.Year))
	meta := metadata{title: strings.TrimSpace(nfo.Title), year: movieYear(year)}
	// Put the declared default first. Other authoritative namespaces remain
	// associated with the movie for exact lookup and duplicate detection.
	for _, preferred := range []bool{true, false} {
		for _, entry := range nfo.IDs {
			if id := ExternalID(entry.Type + ":" + entry.Value); id != "" && entry.Default == preferred {
				meta.merge(metadata{ids: []string{id}})
			}
		}
	}
	return meta, nil
}

func readPlexMatch(data []byte) metadata {
	var meta metadata
	for line := range strings.Lines(string(data)) {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		var id string
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "title":
			meta.title = value
		case "year":
			year, _ := strconv.Atoi(value)
			meta.year = movieYear(year)
		case "tmdbid":
			id = ExternalID("tmdb:" + value)
		case "imdbid":
			value = strings.ToLower(value)
			if !strings.HasPrefix(value, "tt") {
				value = "tt" + value
			}
			id = ExternalID("imdb:" + value)
		case "guid":
			provider, key, ok := strings.Cut(value, "://")
			if ok {
				id = ExternalID(provider + ":" + key)
			}
		}
		if id != "" {
			meta.merge(metadata{ids: []string{id}})
		}
	}
	return meta
}

func movieYear(year int) int {
	if year >= 1880 && year <= 2100 {
		return year
	}
	return 0
}
