package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
)

func tvSeasonSearchIDs(args workflow.Args) (int64, int64, error) {
	placement, season, err := tv.SeasonSearchIDs(args)
	return placement, season, tvProblem(err)
}
