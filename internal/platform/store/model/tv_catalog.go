package model

import "time"

// EpisodeAiring resolves a local episode date using the source's airing rules.
type EpisodeAiring interface {
	ReleaseAt(*string) (*time.Time, error)
}

// TVCatalogSeries is one complete series as TVDB describes it.
type TVCatalogSeries struct {
	TVDBID           int64
	IMDbID           string // Optional series link, used only during ingest.
	Title            string
	Year             *int
	OriginalLanguage string
	Airing           EpisodeAiring // Applies to every dated episode.
	Seasons          []TVCatalogSeason

	// FetchStartedAt is when the caller began to fetch this snapshot. Only
	// RefreshTVSeries uses it, to refuse a snapshot older than the catalog.
	FetchStartedAt time.Time
}

// TVCatalogSeason may have an empty title; the catalog then stores "Specials" or
// "Season N".
type TVCatalogSeason struct {
	TVDBID   int64
	Number   int
	Title    string
	Episodes []TVCatalogEpisode
}

// TVCatalogEpisode may have an empty title; the catalog then stores "TBA".
type TVCatalogEpisode struct {
	TVDBID             int64
	Title              string
	Number             int
	AbsoluteNumber     *int
	AirDate            *string // Local calendar date, yyyy-MM-dd.
	RuntimeMin         *int    // A missing or nonpositive runtime is unknown.
	AiredBeforeSeason  *int
	AiredBeforeEpisode *int
	AiredAfterSeason   *int
}
