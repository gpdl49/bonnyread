package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"context"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// episodeEvaluation is the snapshot one episode slot is evaluated against
// (EVL-002): the compiled profile, the holders and the blocklist are read
// once, before any release is evaluated.
type episodeEvaluation struct {
	engine            releaseparser.Engine
	daily             dailyDates
	dailyIDs          map[string]string
	torrentConfigured bool
	profile           *ent.QualityProfile
	compiled          *evaluate.Compiled
	target            evaluate.Target
	options           evaluate.Options
	libraryGen        int64
	profileGen        int64
}

func (e *episodeEvaluation) verdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	target, err := e.dailyTarget(release.Title)
	if err != nil {
		result := evaluation.NewRelease(id, release, e.libraryGen, e.profileGen)
		result.Reasons = []string{err.Error()}
		return result
	}
	return evaluation.ReleaseVerdict(ctx, id, indexerID, release, e.engine, e.profile, e.compiled, target, e.options, e.libraryGen, e.profileGen, e.torrentConfigured, downloads.TorrentEvaluationTarget)
}

func (e *episodeEvaluation) searchVerdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	return evaluation.SearchVerdict(e.verdict(ctx, id, indexerID, release), release, e.torrentConfigured)
}

func (e *episodeEvaluation) dailyTarget(name string) (evaluate.Target, error) {
	target := e.target
	if e.daily == nil {
		return target, nil
	}
	episode := *target.Episode
	parsed, err := resolveDailyEpisode(e.engine, name, acquisition.TVEpisode{
		Title: episode.SeriesTitle, Season: episode.Season, Episode: episode.Episode, AirDate: episode.AirDate,
	}, e.daily)
	episode.Daily, episode.AirDatePart = parsed.AirDate != "", parsed.AirDatePart
	target.Episode = &episode
	return target, err
}
