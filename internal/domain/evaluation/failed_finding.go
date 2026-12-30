package evaluation

import (
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func hasFailedFinding(r model.Release, code evaluate.Code) bool {
	return r.Evaluation != nil && slices.ContainsFunc(r.Evaluation.Findings, func(f model.EvaluationFinding) bool {
		return f.Code == string(code) && f.Outcome == string(evaluate.Fail)
	})
}
