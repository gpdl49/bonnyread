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
	torrentConfigured bool
	profile           *ent.QualityProfile
	compiled          *evaluate.Compiled
	target            evaluate.Target
	sharedFile        bool
	options           evaluate.Options
	libraryGen        int64
	profileGen        int64
}

func (e *episodeEvaluation) verdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	target := e.target
	target.PartialFileCoverage = e.sharedFile
	return evaluation.ReleaseVerdict(ctx, id, indexerID, release, e.engine, e.profile, e.compiled, target, e.options, e.libraryGen, e.profileGen, e.torrentConfigured, downloads.TorrentEvaluationTarget)
}

func (e *episodeEvaluation) searchVerdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	return evaluation.SearchVerdict(e.verdict(ctx, id, indexerID, release), release, e.torrentConfigured)
}
