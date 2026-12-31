package movie

import (
	"context"
	"net/http"
	"os"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (s *Search) evaluateGrab(ctx context.Context, tx *store.Tx, movie *catalogrow.Movie, selected model.Release, clientSpace evaluate.Space, torrentEnabled bool) (model.Release, error) {
	ctx = evaluation.WithCompiledRules(ctx, &s.rules)
	snapshot, err := LoadEvaluation(ctx, s.engine, tx.Catalog, movie, evaluate.Interactive)
	if err != nil {
		return model.Release{}, err
	}
	if err := snapshot.loadSpace(ctx, tx.Catalog, clientSpace, s.availableBytes); err != nil {
		return model.Release{}, err
	}
	snapshot.torrentConfigured = torrentEnabled
	indexerID := downloads.BlockIdentity(selected.ID, "").Indexer
	release, err := evaluation.RestoreRelease(ctx, tx.Catalog, selected, indexerID)
	if err != nil {
		return model.Release{}, err
	}
	checked := snapshot.SearchVerdict(ctx, selected.ID, indexerID, release)
	if selected.Accepted && checked.Accepted {
		// The seed policy came with the search result (DLD-011).
		checked.Seed = selected.Seed
		return checked, nil
	}
	checked.Accepted = false
	// A report must retain the original explanation if this result was already
	// rejected and its current evaluation would accept.
	if !selected.Accepted && checked.Evaluation != nil && checked.Evaluation.Verdict == string(evaluate.Accept) {
		checked.Reasons, checked.Evaluation = selected.Reasons, selected.Evaluation
	}
	refusal := problem(http.StatusUnprocessableEntity, "release_rejected", "The configured profile rejected this release")
	switch {
	case slices.Contains(checked.Reasons, string(evaluate.Blocklisted)):
		refusal = problem(http.StatusUnprocessableEntity, "release_blocklisted", "This release is on the blocklist")
	case evaluation.HasFailedFinding(checked, evaluate.FreeSpace):
		refusal = problem(http.StatusUnprocessableEntity, "minimum_free_space", "There is insufficient free space for this release and the configured reserve")
	}
	if selected.Accepted && checked.Evaluation != nil && slices.ContainsFunc(checked.Evaluation.Findings, func(f model.EvaluationFinding) bool {
		return f.Stage == string(evaluate.StageIncumbent) && f.Outcome == string(evaluate.Fail)
	}) {
		if err := s.ScheduleResolve(ctx, tx, movie.ID, movie.Slot, s.clock()); err != nil {
			return model.Release{}, err
		}
	}
	if err := writeReleaseDecision(ctx, tx, movie, releasedecision.SourceGrab, "", checked, nil); err != nil {
		return model.Release{}, err
	}
	return model.Release{}, workflow.CommitGrabRefusal(refusal)
}

func (e *Evaluation) loadSpace(ctx context.Context, catalog *ent.Client, clientSpace evaluate.Space, availableBytes func(*os.Root) (*int64, error)) error {
	var err error
	e.Target.FreeSpace, e.Target.MinimumFreeBytes, err = movieSpaceSnapshot(ctx, catalog, clientSpace, availableBytes)
	return err
}
