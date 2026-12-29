// Package arr adapts the Arr release parsers to the shared engine contract.
package arr

import (
	"github.com/gpdl49/bonnyread/internal/releaseparser"
	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/releaseparser/tv"
)

// Engine uses Radarr for movie names and Sonarr for TV names.
type Engine struct{}

var _ releaseparser.Engine = Engine{}

func (Engine) ParseMovie(title string) (releaseparser.MovieRelease, error) {
	parsed, err := movie.Parse(title)
	return movieRelease(parsed), err
}

func (Engine) ParseMovieFolder(name string) (releaseparser.MovieRelease, error) {
	parsed, err := movie.ParseFolder(name)
	return movieRelease(parsed), err
}

func (Engine) ParseMoviePath(path string) (releaseparser.MoviePathRelease, error) {
	parsed, err := movie.ParsePath(path)
	return releaseparser.MoviePathRelease{MovieRelease: movieRelease(parsed.Release), Name: parsed.Name}, err
}

func movieRelease(parsed movie.Release) releaseparser.MovieRelease {
	return releaseparser.MovieRelease{
		Title: parsed.Title, AlternateTitles: parsed.AlternateTitles, Year: parsed.Year,
		SecondaryYear: parsed.SecondaryYear, Editions: parsed.Editions, IMDbID: parsed.IMDbID,
		TMDbID: parsed.TMDbID, Attributes: movieAttributes(parsed.Attributes), Rejected: parsed.Rejected,
	}
}

func movieAttributes(parsed movie.Attributes) releaseparser.MovieAttributes {
	return releaseparser.MovieAttributes{
		Source: parsed.Source, Resolution: parsed.Resolution, ResolutionInferred: parsed.ResolutionInferred,
		Modifier: parsed.Modifier, Codec: parsed.Codec, HDR: parsed.HDR, Languages: parsed.Languages,
		Multi: parsed.Multi, Group: parsed.Group, Revision: releaseparser.Revision(parsed.Revision),
		Hash: parsed.Hash, HardcodedSubs: parsed.HardcodedSubs, Obfuscated: parsed.Obfuscated,
		Extra: parsed.Extra, Episodic: parsed.Episodic,
	}
}

func (Engine) ParseTV(title string) (releaseparser.TVRelease, error) {
	parsed, err := tv.Parse(title)
	return releaseparser.TVRelease(parsed), err
}

func (Engine) ParseTVPath(path string) (releaseparser.TVPathRelease, error) {
	parsed, err := tv.ParsePath(path)
	return releaseparser.TVPathRelease{TVRelease: releaseparser.TVRelease(parsed.Release), Name: parsed.Name}, err
}

func (Engine) ParseTVAttributes(title string) (releaseparser.TVAttributes, error) {
	parsed, err := tv.ParseAttributes(title)
	return releaseparser.TVAttributes{
		Quality: releaseparser.TVQuality(parsed.Quality), Revision: releaseparser.Revision(parsed.Revision),
		Group: parsed.Group, NamedSource: parsed.NamedSource,
	}, err
}

func (Engine) ParseTVLanguages(title string) ([]string, error) {
	return tv.ParseLanguages(title)
}

func (Engine) ParseTVRelease(title string) (releaseparser.TVReleaseFacts, error) {
	parsed, err := releaseparser.ParseTVRelease(title)
	return releaseparser.TVReleaseFacts{
		Structure:   releaseparser.TVRelease(parsed.Structure),
		Attributes:  movieAttributes(parsed.Attributes),
		NamedSource: parsed.NamedSource,
	}, err
}

func (Engine) MatchTVSingleEpisode(release, seriesTitle string, season, episode int) bool {
	return tv.MatchesSingleEpisode(release, seriesTitle, season, episode)
}

func (Engine) MatchTVDailyEpisode(release, seriesTitle, airDate string) (int, bool) {
	return tv.MatchDailyEpisode(release, seriesTitle, airDate)
}

func (Engine) MatchTVCoverage(release, seriesTitle string) (releaseparser.Coverage, int, bool) {
	coverage, offset, ok := tv.MatchCoverage(release, seriesTitle)
	return releaseparser.Coverage(coverage), offset, ok
}
