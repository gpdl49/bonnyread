package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"

	"context"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// movieEvaluation is the snapshot one movie slot is evaluated against
// (EVL-002): the compiled profile, the holders and the blocklist are read
// once, before any release is evaluated.
type movieEvaluation struct {
	engine            releaseparser.Engine
	torrentConfigured bool
	profile           *ent.QualityProfile
	compiled          *evaluate.Compiled
	target            evaluate.Target
	options           evaluate.Options
	libraryGen        int64
	profileGen        int64
}

// terminal download phases (EVL-061); every other phase is InFlight.
var terminalPhases = downloadrow.DownloadTerminalPhases

func (e *movieEvaluation) verdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	return evaluation.ReleaseVerdict(ctx, id, indexerID, release, e.engine, e.profile, e.compiled, e.target, e.options, e.libraryGen, e.profileGen, e.torrentConfigured, downloads.TorrentEvaluationTarget)
}

func (e *movieEvaluation) searchVerdict(ctx context.Context, id, indexerID string, release acquisition.Release) model.Release {
	return evaluation.SearchVerdict(e.verdict(ctx, id, indexerID, release), release, e.torrentConfigured)
}
