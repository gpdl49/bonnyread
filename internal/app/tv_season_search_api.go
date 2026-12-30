package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const (
	tvSeasonSearchAction = workflow.TVSeasonSearchAction
	// Existing nodes can continue processing episode searches during an upgrade.
	tvSeasonSearchQueue = workflow.TVSeasonSearchQueue
)

// R8d binds scoped season replay keys to the HTTP call.
func scopeTVSeasonReplay(call httpapi.Call, args workflow.Args) httpapi.Call {
	call.IdempotencyKey, call.RequestHash = tv.ScopeSeasonReplay(call.IdempotencyKey, call.RequestHash, args)
	return call
}

func (app *App) createTVSeasonSearch(ctx context.Context, tx *store.Tx, args workArgs) (httpapi.Reply, error) {
	job, err := app.tvSearch().CreateSeasonSearch(ctx, tx, args)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	body := tvSeasonSearchJobBody(job)
	reply, err := response(http.StatusAccepted, body)
	reply.Location = "/api/v1/tv/season-searches/" + body.Id
	return reply, err
}

func tvSeasonSearchJobBody(job *rivertype.JobRow) gen.TVSeasonSearchJob {
	return gen.TVSeasonSearchJob{
		Id:    strconv.FormatInt(job.ID, 10),
		State: gen.TVSeasonSearchJobState(appJobState(job.State)),
	}
}

func (app *App) getTVSeasonSearch(ctx context.Context, jobID string) (httpapi.Reply, error) {
	job, err := app.tvSearch().ReadSeasonSearchJob(ctx, jobID, requestPrincipal(ctx).UserID)
	if err != nil {
		return httpapi.Reply{}, tvProblem(err)
	}
	body := tvSeasonSearchJobBody(job)
	if job.State == rivertype.JobStateCompleted {
		var result gen.TVSeasonRecommendations
		if err := json.Unmarshal(job.Output(), &result); err != nil {
			return httpapi.Reply{}, err
		}
		body.Result = &result
	}
	return response(http.StatusOK, body)
}

func tvSeasonSearchIDs(args workArgs) (int64, int64, error) {
	placement, season, err := tv.SeasonSearchIDs(args)
	return placement, season, tvProblem(err)
}

// Project the evaluator's results onto the preview contract before storing
// them in River. The projection has no upstream release or download fields.
func tvSeasonRecommendations(result tv.SeasonSearchResult) gen.TVSeasonRecommendations {
	type ranked struct {
		evaluate.TVSelection
		rank int
	}
	selection := make(map[string]ranked, len(result.Selection))
	for i, pick := range result.Selection {
		selection[pick.Decision.ReleaseID] = ranked{pick, i + 1}
	}
	out := gen.TVSeasonRecommendations{Indexers: make([]gen.TVSeasonIndexerResult, 0, len(result.Indexers))}
	for _, source := range result.Indexers {
		report := gen.TVSeasonIndexerResult{
			IndexerId:  uuid.MustParse(source.IndexerID),
			Outcome:    gen.TVSeasonIndexerResultOutcome(source.Outcome.Outcome),
			Count:      source.Outcome.Count,
			Candidates: make([]gen.TVSeasonCandidate, 0, len(source.Candidates)),
		}
		if source.Outcome.Reason != "" {
			report.Reason = &source.Outcome.Reason
		}
		if source.Outcome.Class != "" {
			report.ErrorClass = &source.Outcome.Class
		}
		if !source.Outcome.RetryAt.IsZero() {
			report.RetryAt = &source.Outcome.RetryAt
		}
		for _, candidate := range source.Candidates {
			decision := candidate.Decision
			pick, ranked := selection[decision.ReleaseID]
			if ranked {
				decision = pick.Decision
			}
			body := gen.TVSeasonCandidate{
				Id: decision.ReleaseID, Title: candidate.Title, Verdict: gen.TVSeasonCandidateVerdict(decision.Verdict),
				FullSeason: decision.FullSeason, Episodes: append([]int{}, decision.Episodes...), Gain: append([]int{}, decision.Gain...),
				Findings: make([]gen.EvaluationFinding, 0, len(decision.Findings)), Selected: pick.Selected, Fallback: pick.Fallback,
			}
			if ranked {
				body.Rank = &pick.rank
				body.SelectionFallback = &decision.SelectionFallback
			}
			for _, finding := range decision.Findings {
				wire := gen.EvaluationFinding{
					Stage: gen.EvaluationFindingStage(finding.Stage), Outcome: gen.EvaluationFindingOutcome(finding.Outcome), Code: string(finding.Code),
				}
				if len(finding.Params) > 0 {
					wire.Params = &finding.Params
				}
				body.Findings = append(body.Findings, wire)
			}
			report.Candidates = append(report.Candidates, body)
		}
		out.Indexers = append(out.Indexers, report)
	}
	return out
}
