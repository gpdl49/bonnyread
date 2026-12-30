package tv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/refresh"
	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvassemble"
	"github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
)

func tvSeriesRef(id string) metadata.Ref {
	return metadata.Ref{Source: "tvdb", Kind: metadata.Series, ID: id}
}

func (s *Catalogue) assembleMergeTarget(ctx context.Context, target string) (tvassemble.Snapshot, error) {
	seen := map[string]bool{}
	for len(seen) < 20 && target != "" && !seen[target] {
		seen[target] = true
		snapshot, err := s.assembler.Assemble(ctx, tvSeriesRef(target))
		if redirect, ok := errors.AsType[*metadata.RedirectedError](err); ok && redirect.To.Source == "tvdb" && redirect.To.Kind == metadata.Series {
			target = redirect.To.ID
			continue
		}
		return snapshot, err
	}
	return tvassemble.Snapshot{}, errors.New("invalid TVDB merge chain")
}

type tvMergeIssue struct {
	From     string                   `json:"from"`
	To       string                   `json:"to"`
	Source   string                   `json:"fromTitle"`
	Target   string                   `json:"toTitle"`
	Episodes []metadata.RelinkEpisode `json:"episodes"`
	Message  string                   `json:"message"`
}

func (s *Catalogue) reconcileTVIdentity(ctx context.Context, root *ent.MetadataRefresh, snapshot tvassemble.Snapshot, at time.Time, fetchErr error) (bool, refresh.Result, error) {
	var target string
	if redirect, ok := errors.AsType[*metadata.RedirectedError](fetchErr); ok && redirect.To.Source == "tvdb" && redirect.To.Kind == metadata.Series {
		target = redirect.To.ID
	}
	if errors.Is(fetchErr, metadata.ErrNotFound) && root.MergeTarget != nil {
		target = *root.MergeTarget
	}
	if target != "" && target != root.RootID {
		source, err := metadatarepo.FindIdentity(ctx, s.db.Catalog, "tvdb", "series", root.RootID)
		if err != nil {
			return true, refresh.Result{}, err
		}
		if source == nil || source.State != externalid.StateActive || metadatarepo.OwnerID(source) != *root.EntityID {
			return true, refresh.Result{Outcome: refresh.OutcomeStale}, nil
		}
		destination, err := s.assembleMergeTarget(ctx, target)
		if err != nil {
			// A failed lookup of the destination is a blocked fold, even
			// when the source ID answered with a confirmed removal.
			outcome, writeErr := s.blockTVFold(ctx, source, root, tvMergeIssue{From: source.Value, To: target,
				Message: "TVDB merge blocked while confirming the destination"}, at)
			return true, outcome, writeErr
		}

		outcome, err := s.applyTVFold(ctx, source, destination, at, root)
		return true, outcome, err
	}
	if errors.Is(fetchErr, metadata.ErrNotFound) {
		err := s.db.Transact(ctx, func(tx *store.Tx) error {
			id, err := metadatarepo.RefreshIdentity(ctx, tx, root, at)
			if err != nil {
				return err
			}
			return catalog.DeleteUpstreamTV(ctx, tx, id, at)
		})
		if errors.Is(err, metadatarepo.ErrIdentityChanged) {
			return true, refresh.Result{Outcome: refresh.OutcomeStale}, nil
		}
		return true, refresh.Result{Outcome: refresh.OutcomeNotFound, Err: fetchErr}, err
	}
	if fetchErr == nil {
		if root.MergeTarget != nil {
			// A complete response for X supersedes a previous merge hint.
			err := s.db.Transact(ctx, func(tx *store.Tx) error {
				id, err := metadatarepo.RefreshIdentity(ctx, tx, root, at)
				if err != nil {
					return err
				}
				if err := tx.Catalog.MetadataRefresh.UpdateOneID(root.ID).ClearMergeTarget().Exec(ctx); err != nil {
					return err
				}
				return metadatarepo.IdentityIssue(ctx, tx, metadatarepo.MergeBlocked, metadatarepo.IdentitySubject(id), nil, at)
			})
			if errors.Is(err, metadatarepo.ErrIdentityChanged) {
				return true, refresh.Result{Outcome: refresh.OutcomeStale}, nil
			}
			if err != nil {
				return false, refresh.Result{}, err
			}
		}
		return s.retryBlockedTVFold(ctx, root, snapshot, at)
	}
	return false, refresh.Result{}, nil
}

func (s *Catalogue) applyTVFold(ctx context.Context, source *ent.ExternalID, snapshot tvassemble.Snapshot, at time.Time, root *ent.MetadataRefresh) (refresh.Result, error) {
	plan, err := catalog.PrepareTVFold(ctx, s.db, source, snapshot, s.tvdb, nil)
	if err != nil {
		return refresh.Result{}, err
	}
	if plan.Blocked {
		return s.blockTVFold(ctx, source, root, tvMergeIssue{From: plan.From, To: plan.To, Source: plan.FromTitle,
			Target: plan.ToTitle, Episodes: plan.Episodes, Message: "TVDB merge blocked by unresolved episode matches"}, at)
	}
	err = s.db.Transact(ctx, func(tx *store.Tx) error {
		if root != nil {
			if _, err := metadatarepo.RefreshIdentity(ctx, tx, root, at); err != nil {
				return err
			}
		}

		return plan.Apply(ctx, tx, at)
	})
	if errors.Is(err, metadatarepo.ErrIdentityChanged) {
		return refresh.Result{Outcome: refresh.OutcomeStale}, nil
	}
	if errors.Is(err, importing.ErrCatalogueFoldBusy) {
		return s.blockTVFold(ctx, source, root, tvMergeIssue{From: plan.From, To: plan.To, Source: plan.FromTitle,
			Target: plan.ToTitle, Message: err.Error()}, at)
	}
	return refresh.Result{Outcome: refresh.OutcomeApplied}, err
}

func (s *Catalogue) blockTVFold(ctx context.Context, source *ent.ExternalID, root *ent.MetadataRefresh, issue tvMergeIssue, at time.Time) (refresh.Result, error) {
	err := s.db.Transact(ctx, func(tx *store.Tx) error {
		if err := metadatarepo.CheckIdentity(ctx, tx, source); err != nil {
			return err
		}
		if issue.Source == "" {
			row, err := tx.Catalog.Entity.Get(ctx, *source.EntityID)
			if err != nil {
				return err
			}
			issue.Source = row.Title
		}
		if issue.Target == "" {
			id, err := metadatarepo.FindIdentity(ctx, tx.Catalog, "tvdb", "series", issue.To)
			if err != nil {
				return err
			}
			if id != nil {
				row, err := tx.Catalog.Entity.Get(ctx, *id.EntityID)
				if err != nil {
					return err
				}
				issue.Target = row.Title
			}
		}
		if root != nil {
			if _, err := metadatarepo.RefreshIdentity(ctx, tx, root, at); err != nil {
				return err
			}
			if err := tx.Catalog.MetadataRefresh.UpdateOneID(root.ID).SetMergeTarget(issue.To).Exec(ctx); err != nil {
				return err
			}
			if _, err := metadatarepo.FinishRefresh(ctx, tx.Catalog, root.ID, metadatarepo.RefreshOutcome{At: at, NextDueAt: at.Add(24 * time.Hour)}); err != nil {
				return err
			}
		}
		return metadatarepo.IdentityIssue(ctx, tx, metadatarepo.MergeBlocked, metadatarepo.IdentitySubject(source), issue, at)
	})
	if errors.Is(err, metadatarepo.ErrIdentityChanged) {
		return refresh.Result{Outcome: refresh.OutcomeStale}, nil
	}
	return refresh.Result{Outcome: refresh.OutcomeConflict, Err: catalog.ErrTVFoldBlocked}, err
}

func (s *Catalogue) retryBlockedTVFold(ctx context.Context, root *ent.MetadataRefresh, snapshot tvassemble.Snapshot, at time.Time) (bool, refresh.Result, error) {
	rows, err := s.db.Catalog.HealthIssue.Query().Where(healthissue.CheckIDEQ(metadatarepo.IdentityCheckID),
		healthissue.CodeEQ(metadatarepo.MergeBlocked), healthissue.ResolvedAtIsNil()).All(ctx)
	if err != nil {
		return false, refresh.Result{}, err
	}
	for _, row := range rows {
		var issue tvMergeIssue
		if err := json.Unmarshal(row.Args, &issue); err != nil {
			return false, refresh.Result{}, err
		}
		if issue.To != root.RootID {
			continue
		}
		source, err := metadatarepo.FindIdentity(ctx, s.db.Catalog, "tvdb", "series", issue.From)
		if err != nil {
			return false, refresh.Result{}, err
		}
		if source == nil || source.State != externalid.StateActive {
			continue
		}
		_, fetchErr := s.tvdb.Fetch(ctx, tvSeriesRef(issue.From), metadata.FetchOpts{})
		redirect, redirected := errors.AsType[*metadata.RedirectedError](fetchErr)
		oldRoot, rootErr := metadatarepo.New(s.db).RefreshRoot(ctx, "tvdb", "series", issue.From)
		if rootErr != nil && !ent.IsNotFound(rootErr) {
			return false, refresh.Result{}, rootErr
		}
		hinted := oldRoot != nil && oldRoot.MergeTarget != nil && *oldRoot.MergeTarget == issue.To
		destination := redirected && redirect.To == tvSeriesRef(issue.To)
		if redirected && !destination && redirect.To.Source == "tvdb" && redirect.To.Kind == metadata.Series {
			resolved, err := s.assembleMergeTarget(ctx, redirect.To.ID)
			destination = err == nil && resolved.Series.Ref == snapshot.Series.Ref
		}
		if destination || hinted && errors.Is(fetchErr, metadata.ErrNotFound) {
			result, err := s.applyTVFold(ctx, source, snapshot, at, nil)
			// A conflict leaves the target catalogue unchanged too, but the
			// worker's schedule must still advance to its next regular retry.
			if err == nil {
				due := at.Add(24 * time.Hour)
				if result.Outcome == refresh.OutcomeApplied {
					due = at
				}
				_, err = metadatarepo.New(s.db).FinishRefresh(ctx, root.ID, metadatarepo.RefreshOutcome{At: at, NextDueAt: due})
			}
			return true, result, err
		}
	}
	return false, refresh.Result{}, nil
}

func (s *Catalogue) RelinkMetadata(ctx context.Context, request metadata.RelinkRequest) (metadata.RelinkImpact, error) {
	ctx = metadata.WithLane(ctx, metadata.LaneInteractive)
	if err := request.Validate(); err != nil {
		return metadata.RelinkImpact{}, err
	}
	from, err := metadatarepo.FindIdentity(ctx, s.db.Catalog, "tvdb", "series", request.From)
	if err != nil {
		return metadata.RelinkImpact{}, err
	}
	if from == nil {
		return metadata.RelinkImpact{}, metadata.ErrRelinkSource
	}
	if from.State != externalid.StateDeleted {
		row, err := s.db.Catalog.HealthIssue.Query().Where(healthissue.CheckIDEQ(metadatarepo.IdentityCheckID),
			healthissue.CodeEQ(metadatarepo.MergeBlocked), healthissue.SubjectEQ(metadatarepo.IdentitySubject(from)),
			healthissue.ResolvedAtIsNil()).Only(ctx)
		if ent.IsNotFound(err) {
			return metadata.RelinkImpact{}, metadata.ErrRelinkSource
		}
		if err != nil {
			return metadata.RelinkImpact{}, err
		}
		var issue tvMergeIssue
		if err := json.Unmarshal(row.Args, &issue); err != nil {
			return metadata.RelinkImpact{}, err
		}
		if from.State != externalid.StateActive || issue.From != request.From || issue.To != request.To {
			return metadata.RelinkImpact{}, metadata.ErrRelinkSource
		}
	}
	snapshot, err := s.assembler.Assemble(ctx, tvSeriesRef(request.To))
	if err != nil {
		return metadata.RelinkImpact{}, fmt.Errorf("%w: %v", metadata.ErrRelinkTarget, err)
	}
	plan, err := catalog.PrepareTVFold(ctx, s.db, from, snapshot, s.tvdb, request.Confirmed)
	if errors.Is(err, catalog.ErrTVFoldBlocked) {
		return metadata.RelinkImpact{}, metadata.ErrRelinkPreview
	}
	if err != nil {
		return metadata.RelinkImpact{}, err
	}
	impact := metadata.RelinkImpact{From: plan.From, To: plan.To, FromTitle: plan.FromTitle, ToTitle: plan.ToTitle,
		Fold: plan.IsFold(), Blocked: plan.Blocked, Episodes: plan.Episodes}
	// Hash the provider's mapping before any per-episode confirmations.
	for i := range impact.Episodes {
		if impact.Episodes[i].Verdict == "confirmed" {
			impact.Episodes[i].Verdict = "conflict"
			impact.Blocked = true
		}
	}
	impact.Seal()
	if request.Preview == "" {
		return impact, nil
	}
	if impact.Preview != request.Preview {
		return metadata.RelinkImpact{}, metadata.ErrRelinkPreview
	}
	if plan.Blocked {
		return impact, nil
	}
	err = s.db.Transact(ctx, func(tx *store.Tx) error {
		return plan.Apply(ctx, tx, s.now().UTC())
	})
	impact.Applied = err == nil
	impact.Blocked = false
	return impact, err
}
