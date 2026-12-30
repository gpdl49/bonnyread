package app

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/releasedecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// grabRefusal lets the operation commit an explainable decision while returning
// the normal HTTP problem to the caller.
type grabRefusal struct{ problem error }

func (r *grabRefusal) Error() string { return r.problem.Error() }
func (r *grabRefusal) Unwrap() error { return r.problem }

func (app *App) evaluateGrab(ctx context.Context, tx *store.Tx, movie *store.Movie, selected model.Release, clientSpace evaluate.Space, torrentEnabled bool) (model.Release, error) {
	snapshot, err := loadMovieEvaluation(ctx, app.releaseParser, tx.Catalog, movie, evaluate.Interactive)
	if err != nil {
		return model.Release{}, err
	}
	if err := snapshot.loadSpace(ctx, tx.Catalog, clientSpace); err != nil {
		return model.Release{}, err
	}
	snapshot.torrentConfigured = torrentEnabled
	release := acquisition.Release{Title: selected.Title, Protocol: selected.Protocol, Size: selected.SizeBytes, Download: selected.NZBURL}
	checked := snapshot.searchVerdict(ctx, selected.ID, downloads.BlockIdentity(selected.ID, "").Indexer, release)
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
	case hasFailedFinding(checked, evaluate.FreeSpace):
		refusal = problem(http.StatusUnprocessableEntity, "minimum_free_space", "There is insufficient free space for this release and the configured reserve")
	}
	if err := writeReleaseDecision(ctx, tx, movie, releasedecision.SourceGrab, "", checked, nil); err != nil {
		return model.Release{}, err
	}
	return model.Release{}, &grabRefusal{problem: refusal}
}

func hasFailedFinding(r model.Release, code evaluate.Code) bool {
	return r.Evaluation != nil && slices.ContainsFunc(r.Evaluation.Findings, func(f model.EvaluationFinding) bool {
		return f.Code == string(code) && f.Outcome == string(evaluate.Fail)
	})
}

func (e *movieEvaluation) loadSpace(ctx context.Context, catalog *ent.Client, clientSpace evaluate.Space) error {
	var err error
	e.target.FreeSpace, e.target.MinimumFreeBytes, err = movieSpaceSnapshot(ctx, catalog, clientSpace)
	return err
}

func commitGrabRefusal(err error) (error, bool) {
	var refused *grabRefusal
	if errors.As(err, &refused) {
		return refused.problem, true
	}
	return nil, false
}
