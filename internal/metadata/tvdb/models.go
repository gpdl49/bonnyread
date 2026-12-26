package tvdb

import "encoding/json"

// Series is the extended record used to identify a show and its season orders.
type Series struct {
	ID                int64        `json:"id"`
	Name              string       `json:"name"`
	Year              string       `json:"year"`
	FirstAired        string       `json:"firstAired"`
	AirsTime          string       `json:"airsTime"`
	Country           string       `json:"country"`
	OriginalCountry   string       `json:"originalCountry"`
	OriginalLanguage  string       `json:"originalLanguage"`
	DefaultSeasonType int64        `json:"defaultSeasonType"`
	Status            Status       `json:"status"`
	Seasons           []Season     `json:"seasons"`
	Aliases           []Alias      `json:"aliases"`
	Translations      Translations `json:"translations"`
}

// Status is a series status record; Name is "Continuing", "Ended" or
// "Upcoming" (TVDB v4 OpenAPI Status, SeriesExtendedRecord.status).
type Status struct {
	Name string `json:"name"`
}

type Season struct {
	ID     int64      `json:"id"`
	Number int        `json:"number"`
	Name   string     `json:"name"`
	Type   SeasonType `json:"type"`
}

type SeasonType struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type Alias struct {
	Language string `json:"language"`
	Name     string `json:"name"`
}

type Translations struct {
	NameTranslations     []Translation `json:"nameTranslations"`
	OverviewTranslations []Translation `json:"overviewTranslations"`
	Aliases              []string      `json:"alias"`
}

type Translation struct {
	Language  string   `json:"language"`
	Name      string   `json:"name"`
	Overview  string   `json:"overview"`
	Aliases   []string `json:"aliases"`
	IsAlias   bool     `json:"isAlias"`
	IsPrimary bool     `json:"isPrimary"`
}

type Episode struct {
	ID                   int64    `json:"id"`
	SeriesID             int64    `json:"seriesId"`
	Name                 string   `json:"name"`
	SeasonNumber         int      `json:"seasonNumber"`
	Number               int      `json:"number"`
	AbsoluteNumber       *int     `json:"absoluteNumber"`
	Aired                *string  `json:"aired"`             // Local calendar date as supplied by TVDB.
	RuntimeMin           *int     `json:"runtime,omitempty"` // Positive whole minutes, when supplied.
	AirsBeforeSeason     *int     `json:"airsBeforeSeason"`
	AirsBeforeEpisode    *int     `json:"airsBeforeEpisode"`
	AirsAfterSeason      *int     `json:"airsAfterSeason"`
	NameTranslations     []string `json:"nameTranslations"`
	OverviewTranslations []string `json:"overviewTranslations"`
}

func (episode *Episode) UnmarshalJSON(data []byte) error {
	type fields Episode
	decoded := struct {
		*fields
		Runtime json.RawMessage `json:"runtime"`
	}{fields: (*fields)(episode)}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	// An unusable runtime should not invalidate the rest of the episode page.
	episode.RuntimeMin = nil
	var minutes int
	if len(decoded.Runtime) > 0 && json.Unmarshal(decoded.Runtime, &minutes) == nil && minutes > 0 {
		episode.RuntimeMin = &minutes
	}
	return nil
}

type EpisodeOrder string

const (
	DefaultOrder  EpisodeOrder = "default"
	AbsoluteOrder EpisodeOrder = "absolute"
)

type EpisodePage struct {
	SeriesID int64
	Episodes []Episode
	NextPage *int
}

type identity struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type remoteMatch struct {
	Series  *identity `json:"series"`
	Episode *identity `json:"episode"`
}

type update struct {
	RecordID    int64  `json:"recordId"`
	SeriesID    int64  `json:"seriesId"`
	Timestamp   int64  `json:"timeStamp"`
	Method      int    `json:"methodInt"`
	MergeToID   int64  `json:"mergeToId"`
	MergeToType string `json:"mergeToType"`
}
