package tmdb

import "time"

type MovieSummary struct {
	ID               int64  `json:"id"`
	Title            string `json:"title"`
	OriginalTitle    string `json:"original_title"`
	OriginalLanguage string `json:"original_language"`
	ReleaseDate      string `json:"release_date"`
}

// Year returns the primary release year, or zero when the date is missing or invalid.
func (m MovieSummary) Year() int { return dateYear(m.ReleaseDate) }

// TVSummary identifies a series in title search results.
type TVSummary struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	FirstAirDate string `json:"first_air_date"`
}

// Year returns the first air year, or zero when the date is missing or invalid.
func (t TVSummary) Year() int { return dateYear(t.FirstAirDate) }

func dateYear(value string) int {
	date, err := time.Parse(time.DateOnly, value)
	if err != nil {
		return 0
	}
	return date.Year()
}

type Movie struct {
	MovieSummary
	ImagePaths
	Rating
	Runtime      int         `json:"runtime"` // minutes
	Overview     string      `json:"overview"`
	Tagline      string      `json:"tagline"`
	Status       string      `json:"status"`
	Genres       []Genre     `json:"genres"`
	Collection   *Collection `json:"belongs_to_collection"`
	IMDbID       string      `json:"imdb_id"`
	ExternalIDs  ExternalIDs `json:"external_ids"`
	Images       Images      `json:"images"`
	ReleaseDates struct {
		Results []CountryReleases `json:"results"`
	} `json:"release_dates"`
	AlternativeTitles struct {
		Titles []AlternativeTitle `json:"titles"`
	} `json:"alternative_titles"`
	Translations struct {
		Translations []Translation `json:"translations"`
	} `json:"translations"`
}

// TV contains only the fields TMDb contributes to series enrichment.
type TV struct {
	ID int64 `json:"id"`
	ImagePaths
	Rating
	ExternalIDs    ExternalIDs `json:"external_ids"`
	Images         Images      `json:"images"`
	ContentRatings struct {
		Results []ContentRating `json:"results"`
	} `json:"content_ratings"`
}

type ExternalIDs struct {
	IMDbID      string `json:"imdb_id"`
	TVDBID      int64  `json:"tvdb_id"`
	WikidataID  string `json:"wikidata_id"`
	FacebookID  string `json:"facebook_id"`
	InstagramID string `json:"instagram_id"`
	TwitterID   string `json:"twitter_id"`
}

type Genre struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type Collection struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	ImagePaths
}

type CountryReleases struct {
	Country      string    `json:"iso_3166_1"`
	ReleaseDates []Release `json:"release_dates"`
}

// Release types describe premiere, limited theatrical, theatrical, digital,
// physical, and television releases, in that order starting at 1.
type Release struct {
	ReleaseDate   string `json:"release_date"`
	Certification string `json:"certification"`
	Language      string `json:"iso_639_1"`
	Type          int    `json:"type"`
	Note          string `json:"note"`
}

type AlternativeTitle struct {
	Country string `json:"iso_3166_1"`
	Title   string `json:"title"`
	Type    string `json:"type"`
}

type Translation struct {
	Country  string `json:"iso_3166_1"`
	Language string `json:"iso_639_1"`
	Data     struct {
		Title    string `json:"title"`
		Overview string `json:"overview"`
		Tagline  string `json:"tagline"`
		Runtime  int    `json:"runtime"`
	} `json:"data"`
}

type ContentRating struct {
	Country string `json:"iso_3166_1"`
	Rating  string `json:"rating"`
}

type Rating struct {
	VoteAverage float64 `json:"vote_average"`
	VoteCount   int     `json:"vote_count"`
}

type ImagePaths struct {
	PosterPath   string `json:"poster_path"`
	BackdropPath string `json:"backdrop_path"`
}

type Images struct {
	Posters   []Image `json:"posters"`
	Backdrops []Image `json:"backdrops"`
	Logos     []Image `json:"logos"`
}

type Image struct {
	FilePath string `json:"file_path"`
	Language string `json:"iso_639_1"` // empty for untagged images
	Width    int    `json:"width"`
	Height   int    `json:"height"`
	Rating
}

type Page[T any] struct {
	Number       int `json:"page"`
	TotalPages   int `json:"total_pages"`
	TotalResults int `json:"total_results"`
	Results      []T `json:"results"`
}
