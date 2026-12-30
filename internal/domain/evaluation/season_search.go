package evaluation

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type SeasonCandidate struct {
	Title       string
	Decision    evaluate.Decision
	PackRelease *model.Release
}

type SeasonIndexerResult struct {
	IndexerID  string
	Outcome    acquisition.Outcome
	Candidates []SeasonCandidate
}

type SeasonSearchResult struct {
	Indexers  []SeasonIndexerResult
	Selection []evaluate.TVSelection
}
