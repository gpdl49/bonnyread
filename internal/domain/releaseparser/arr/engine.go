// Package arr adapts the Arr release parsers to the shared engine contract.
package arr

import (
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr/movie"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr/tv"
)

// Engine uses Radarr for movie names and Sonarr for TV names.
type Engine struct{}

var _ releaseparser.Engine = Engine{}

func (Engine) ParseMovie(title string) (releaseparser.MovieRelease, error) {
	return movie.Parse(title)
}

func (Engine) ParseMovieFolder(name string) (releaseparser.MovieRelease, error) {
	return movie.ParseFolder(name)
}

func (Engine) ParseMoviePath(path string) (releaseparser.MoviePathRelease, error) {
	parsed, err := movie.ParsePath(path)
	return releaseparser.MoviePathRelease{MovieRelease: parsed.Release, Name: parsed.Name}, err
}

func (Engine) ParseTV(title string) (releaseparser.TVRelease, error) {
	return tv.Parse(title)
}

func (Engine) ParseTVPath(path string) (releaseparser.TVPathRelease, error) {
	parsed, err := tv.ParsePath(path)
	return releaseparser.TVPathRelease{TVRelease: parsed.Release, Name: parsed.Name}, err
}

func (Engine) ParseTVAttributes(title string) (releaseparser.TVAttributes, error) {
	return tv.ParseAttributes(title)
}

func (Engine) ParseTVLanguages(title string) ([]string, error) {
	return tv.ParseLanguages(title)
}

func (engine Engine) ParseTVRelease(title string) (releaseparser.TVReleaseFacts, error) {
	structure, err := tv.Parse(title)
	if err != nil && !errors.Is(err, releaseparser.ErrNotParsed) {
		return releaseparser.TVReleaseFacts{}, err
	}
	return releaseparser.TVFactsFromStructure(engine, title, structure)
}

// ParseTVCutoffFacts reads quality for a profile with no scored formats.
func (Engine) ParseTVCutoffFacts(title string) (releaseparser.TVReleaseFacts, error) {
	quality, named, err := tv.ParseCutoffQuality(title)
	return releaseparser.TVReleaseFacts{NamedSource: named, Attributes: releaseparser.MovieAttributes{
		Source: quality.Source, Resolution: quality.Resolution, Modifier: quality.Modifier,
	}}, err
}

func (Engine) MatchTVSingleEpisode(release, seriesTitle string, season, episode int, seriesYear ...int) bool {
	return tv.MatchesSingleEpisode(release, seriesTitle, season, episode, seriesYear...)
}

func (Engine) MatchTVDailyEpisode(release, seriesTitle, airDate string, seriesYear ...int) (int, bool) {
	return tv.MatchDailyEpisode(release, seriesTitle, airDate, seriesYear...)
}

func (Engine) MatchTVCoverage(release, seriesTitle string, seriesYear ...int) (releaseparser.Coverage, int, bool) {
	return tv.MatchCoverage(release, seriesTitle, seriesYear...)
}
