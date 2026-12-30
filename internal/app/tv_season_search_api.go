package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"
	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

const (
	tvSeasonSearchAction = workflow.TVSeasonSearchAction
	// Existing nodes can continue processing episode searches during an upgrade.
	tvSeasonSearchQueue = workflow.TVSeasonSearchQueue
)

func tvSeasonSearchArgs(ctx context.Context, catalog *ent.Client, call httpapi.Call) (workArgs, error) {
	seriesID, err := tvCatalogID(call.SeriesID)
	if err != nil {
		return workArgs{}, err
	}
	seasonID, err := tvCatalogID(call.SeasonID)
	if err != nil {
		return workArgs{}, err
	}
	if err := tvSeasonBelongsToSeries(ctx, catalog, seriesID, seasonID); err != nil {
		return workArgs{}, err
	}
	placement, err := catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(tvMonitoringSlotID),
		titleslot.HasTitleWith(title.KindEQ(title.KindSeries), title.MediaKindEQ(title.MediaKindTv), title.EntityIDEQ(seriesID))).Only(ctx)
	if ent.IsNotFound(err) {
		if err := authorizeTarget(ctx, tvSearchPermission, access.Target{Kind: access.KindTV}); err != nil {
			return workArgs{}, err
		}
		return workArgs{}, tvSeasonSearchConflict()
	}
	if err != nil {
		return workArgs{}, err
	}
	if err := authorizeTVSeasonPlacement(ctx, catalog, placement); err != nil {
		return workArgs{}, err
	}
	return workArgs{Action: tvSeasonSearchAction, Target: call.SeasonID, Requester: requestPrincipal(ctx).UserID,
		TVSeasonPlacement: strconv.FormatInt(placement.ID, 10), TVSeasonRoot: placement.RootFolderID}, nil
}

func tvSeasonBelongsToSeries(ctx context.Context, catalog *ent.Client, series, season int64) error {
	found, err := catalog.Entity.Query().Where(entity.IDEQ(season), entity.KindEQ(entity.KindSeason), entity.ParentIDEQ(series)).Exist(ctx)
	if err == nil && !found {
		return problem(http.StatusNotFound, "not_found", "TV season not found in this series.")
	}
	return err
}

func scopeTVSeasonReplay(call httpapi.Call, args workArgs) httpapi.Call {
	if call.IdempotencyKey != "" {
		// Operation keys are stored in a shared table. Scope the key to the
		// requester and bind replay to the resolved placement and root.
		call.IdempotencyKey = "tv-season:" + args.Requester + ":" + call.IdempotencyKey
		call.RequestHash += ":" + args.TVSeasonPlacement + ":" + args.TVSeasonRoot
	}
	return call
}

func (app *App) createTVSeasonSearch(ctx context.Context, tx *store.Tx, args workArgs) (httpapi.Reply, error) {
	placement, season, err := tvSeasonSearchIDs(args)
	if err != nil {
		return httpapi.Reply{}, err
	}
	if _, err := readTVSeasonEvaluation(ctx, app.releaseParser, tx.Catalog, placement, season, app.clock(), ""); err != nil {
		return httpapi.Reply{}, err
	}
	args.Owner = app.server.OwnerName
	job, err := app.enqueue(ctx, tx, args, 0)
	if err != nil {
		return httpapi.Reply{}, err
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
	id, err := tvCatalogID(jobID)
	if err != nil {
		return httpapi.Reply{}, err
	}
	job, err := app.store.Queue.JobGet(ctx, id)
	if errors.Is(err, rivertype.ErrNotFound) {
		return httpapi.Reply{}, tvSeasonSearchNotFound()
	}
	if err != nil {
		return httpapi.Reply{}, err
	}
	var args workArgs
	if job.Kind != args.Kind() || json.Unmarshal(job.EncodedArgs, &args) != nil || args.Action != tvSeasonSearchAction {
		return httpapi.Reply{}, tvSeasonSearchNotFound()
	}
	if err := authorizeTVSeasonSearchJob(ctx, app.store.Catalog, args); err != nil {
		return httpapi.Reply{}, err
	}
	if time.Since(job.CreatedAt) > managed.IndexerSearchTTL {
		return httpapi.Reply{}, problem(http.StatusUnprocessableEntity, "search_expired", "Season search results have expired.")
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

func tvSeasonSearchNotFound() error {
	return problem(http.StatusNotFound, "not_found", "TV season search not found.")
}

func tvSeasonSearchIDs(args workArgs) (placement, season int64, err error) {
	placement, err = tvCatalogID(args.TVSeasonPlacement)
	if err != nil {
		return 0, 0, tvSeasonSearchNotFound()
	}
	season, err = tvCatalogID(args.Target)
	if err != nil {
		return 0, 0, tvSeasonSearchNotFound()
	}
	return placement, season, nil
}

func authorizeTVSeasonSearchJob(ctx context.Context, catalog *ent.Client, args workArgs) error {
	if args.Requester == "" || args.Requester != requestPrincipal(ctx).UserID {
		return tvSeasonSearchNotFound()
	}
	id, season, err := tvSeasonSearchIDs(args)
	if err != nil {
		return err
	}
	placement, err := catalog.TitleSlot.Query().Where(titleslot.IDEQ(id), titleslot.RootFolderIDEQ(args.TVSeasonRoot)).
		WithTitle().Only(ctx)
	if ent.IsNotFound(err) {
		return tvSeasonSearchNotFound()
	}
	if err != nil {
		return err
	}
	if err := authorizeTVSeasonPlacement(ctx, catalog, placement); err != nil {
		return err
	}
	return tvSeasonBelongsToSeries(ctx, catalog, valueOf(placement.Edges.Title.EntityID), season)
}

// Project the evaluator's results onto the preview contract before storing
// them in River. The projection has no upstream release or download fields.
func tvSeasonRecommendations(result tvSeasonSearchResult) gen.TVSeasonRecommendations {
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
