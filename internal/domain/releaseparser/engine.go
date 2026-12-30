package releaseparser

// Engine parses release names and matches TV coordinates.
type Engine interface {
	ParseMovie(title string) (MovieRelease, error)
	ParseMovieFolder(name string) (MovieRelease, error)
	ParseMoviePath(path string) (MoviePathRelease, error)
	ParseTV(title string) (TVRelease, error)
	ParseTVPath(path string) (TVPathRelease, error)
	ParseTVAttributes(title string) (TVAttributes, error)
	ParseTVLanguages(title string) ([]string, error)
	ParseTVRelease(title string) (TVReleaseFacts, error)
	MatchTVSingleEpisode(release, seriesTitle string, season, episode int, seriesYear ...int) bool
	MatchTVDailyEpisode(release, seriesTitle, airDate string, seriesYear ...int) (offset int, ok bool)
	MatchTVCoverage(release, seriesTitle string, seriesYear ...int) (coverage Coverage, offset int, ok bool)
}

// MoviePathRelease carries the name used in a movie path fallback.
type MoviePathRelease struct {
	MovieRelease
	Name string
}

// TVPathRelease carries the name used in a TV path fallback.
type TVPathRelease struct {
	TVRelease
	Name string
}

// TVReleaseFacts combines TV numbering and video observations. Names without
// numbering can still carry attributes.
type TVReleaseFacts struct {
	Structure   TVRelease
	Attributes  MovieAttributes
	NamedSource bool
}

// MovieRelease contains the structure and metadata found in a movie release name.
// Zero years, IDs, and resolution and empty strings indicate absent values.
type MovieRelease struct {
	Title           string
	AlternateTitles []string
	Year            int
	SecondaryYear   int
	Editions        []string
	IMDbID          string
	TMDbID          int
	Attributes      MovieAttributes
	// Rejected reports that Radarr's ParseMovieTitle would return no result:
	// the title fails its pre-parse validation (password yEnc posts, no
	// letter or digit, hashed names) or none of its title rules match. The
	// yearless fallbacks below still fill the other fields of a rejected
	// release, so attribute observations stay available.
	Rejected bool
}

type MovieAttributes struct {
	Source             string
	Resolution         int
	ResolutionInferred bool
	Modifier           string
	Codec              string
	HDR                []string
	Languages          []string
	Multi              bool
	Group              string
	Revision           Revision
	Hash               string
	HardcodedSubs      []string
	Obfuscated         bool
	Extra              bool // Sample or trailer.
	Episodic           bool // Episode, season or daily date markers.
}

type Revision struct {
	Real     int  `json:"real"`
	Version  int  `json:"version"`
	IsRepack bool `json:"is_repack"`
}

// TVRelease is the TV structure of a release name. Seasons, Episodes and
// AbsoluteNumbers are ascending. Season 0 accompanies absolute-only and
// daily numbering, as in Sonarr.
type TVRelease struct {
	// Title is the series title as written in the name, with dots and
	// underscores read as spaces. It is empty when the name has no title.
	Title           string
	AllTitles       []string
	Year            int
	Seasons         []int
	Episodes        []int
	AbsoluteNumbers []int
	// SpecialAbsoluteNumber is a fractional absolute number such as 12.5.
	SpecialAbsoluteNumber string
	// AirDate is yyyy-MM-dd for daily numbering.
	AirDate     string
	AirDatePart int
	// AirDateOffset and AirDateSuffix delimit the date and optional part in the parsed name.
	AirDateOffset int    `json:"-"`
	AirDateSuffix string `json:"-"`
	FullSeason    bool
	PartialSeason bool
	SeasonPart    int
	SeasonExtra   bool
	SplitEpisode  bool
	MiniSeries    bool
	Special       bool
	SubGroup      string
	Hash          string
	// Tokens is the part of the name after the numbering.
	Tokens string
	// Name is the release name the structure was read from: the input, or
	// the input with a reversed name turned around. Sonarr reads quality,
	// group and languages from this name.
	Name string
}

// MultiSeason reports a release covering several seasons.
func (r TVRelease) MultiSeason() bool { return len(r.Seasons) > 1 }

// PossibleSpecial reports Sonarr's IsPossibleSpecialEpisode heuristic.
func (r TVRelease) PossibleSpecial() bool {
	return r.AirDate == "" && r.Title == "" && (len(r.Episodes) == 0 || len(r.Seasons) > 0 && r.Seasons[0] == 0) ||
		r.Title != "" && r.Special ||
		len(r.Episodes) == 1 && r.Episodes[0] == 0
}

// TVQuality is a Sonarr quality projected onto Bonnyread's attribute
// vocabulary. Source is empty and Modifier is empty for an unknown quality.
type TVQuality struct {
	Source     string
	Resolution int
	Modifier   string
}

// TVAttributes contains the release-name observations Sonarr reads independently
// of numbering.
type TVAttributes struct {
	Quality  TVQuality
	Revision Revision
	Group    string
	// NamedSource distinguishes a source token from resolution, codec or extension defaults.
	NamedSource bool
}

// Coverage is the standard season and episode set that a multi-episode
// release or a season pack names.
type Coverage struct {
	Season int
	// Episodes lists the named episodes in ascending, consecutive order.
	// It is nil for a full season.
	Episodes   []int
	FullSeason bool
}
