package api

import (
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
)

// EvaluationBody renders a stored evaluation for the API.
func EvaluationBody(r evaluation.RankedRelease) map[string]any {
	e := r.Evaluation
	findings := make([]map[string]any, 0, len(e.Findings))
	for _, f := range e.Findings {
		finding := map[string]any{"stage": f.Stage, "code": f.Code, "outcome": f.Outcome}
		if len(f.Params) > 0 {
			finding["params"] = f.Params
		}
		findings = append(findings, finding)
	}
	formats := make([]map[string]any, 0, len(e.Formats))
	for _, f := range e.Formats {
		formats = append(formats, map[string]any{"name": f.Name, "score": f.Score})
	}
	body := map[string]any{
		"verdict": e.Verdict, "quality": e.Quality, "score": e.Score, "formats": formats, "findings": findings,
		"revision":  map[string]any{"version": e.Revision.Version, "real": e.Revision.Real},
		"profileId": e.ProfileID, "profileName": e.ProfileName, "profileVersion": e.ProfileVersion,
	}
	if r.Rank > 0 {
		body["rank"] = r.Rank
	}
	if r.LostTo != "" {
		body["lostTo"] = map[string]any{"releaseId": r.LostTo, "key": string(r.Key)}
	}
	return body
}
