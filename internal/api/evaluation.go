package api

import (
	"strconv"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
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

func ReleaseDecisionBody(row *ent.ReleaseDecision) gen.ReleaseDecision {
	findings := make([]gen.EvaluationFinding, 0, len(row.Params))
	for _, finding := range row.Params {
		f := gen.EvaluationFinding{Code: finding.Code, Stage: gen.EvaluationFindingStage(finding.Stage),
			Outcome: gen.EvaluationFindingOutcome(finding.Outcome)}
		if len(finding.Params) != 0 {
			f.Params = &finding.Params
		}
		findings = append(findings, f)
	}
	return gen.ReleaseDecision{
		Id: row.ID, ReleaseKey: row.ReleaseKey, IndexerId: row.IndexerID, Title: row.Title, Slot: row.Slot,
		ItemIds: decisionItemIDs(row.ItemIds), GainItemIds: decisionItemIDs(row.GainItemIds),
		Verdict: gen.ReleaseDecisionVerdict(row.Verdict), Codes: row.Codes, Findings: findings, ProfileGeneration: row.ProfileGen,
		LibraryGeneration: row.LibraryGen, DownloadId: row.DownloadID, Source: gen.ReleaseDecisionSource(row.Source), CreatedAt: row.CreatedAt,
	}
}

func decisionItemIDs(ids []int) []string {
	result := make([]string, 0, len(ids))
	for _, id := range ids {
		result = append(result, strconv.Itoa(id))
	}
	return result
}
