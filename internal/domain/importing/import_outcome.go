package importing

import (
	"context"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

// The download lifecycle's side of an import refusal (05-downloads.md
// DLD-086). The movie and TV episode importers place one journaled file for
// every target of a Download, so a refusal rejects each pending target with
// the same code. importpipeline.Decide then picks the next phase under the
// user's reason policy, and the terminal steps record each target's outcome.

// refusalOutcome builds the ImportOutcome of a refusal: every pending target
// rejected with the code the workflow detail stands for. A Download without
// targets (recorded before targets existed) gets a request-scope rejection.
func refusalOutcome(ctx context.Context, catalog *ent.Client, row *ent.Download, code importpipeline.Code) (importpipeline.Outcome, error) {
	targets, err := catalog.DownloadTarget.Query().
		Where(downloadtarget.DownloadIDEQ(row.ID), downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).
		Order(downloadtarget.ByID()).All(ctx)
	if err != nil {
		return importpipeline.Outcome{}, err
	}
	rejection := importpipeline.Reject(code, nil)
	if len(targets) == 0 {
		return importpipeline.NewOutcome(row.ID, row.ID, nil, rejection.WithScope(importpipeline.ScopeRequest)), nil
	}
	results := make([]importpipeline.TargetResult, 0, len(targets))
	for _, t := range targets {
		results = append(results, importpipeline.Rejected(importpipeline.Target{TargetID: t.ID, ItemID: t.ItemID, SlotID: t.SlotDefinitionID}, rejection))
	}
	return importpipeline.NewOutcome(row.ID, row.ID, results), nil
}

// DecideRefusal returns what the lifecycle does with a refusal described by
// a workflow detail. A detail that stands for no code needs the user.
func DecideRefusal(ctx context.Context, catalog *ent.Client, row *ent.Download, detail string) (importpipeline.Lifecycle, error) {
	reasons, err := LoadReasonPolicy(ctx, catalog)
	if err != nil {
		return importpipeline.Lifecycle{}, err
	}
	code, ok := importpipeline.DetailCode(detail)
	if !ok {
		return importpipeline.Lifecycle{Next: importpipeline.NextBlocked, Class: importpipeline.ClassNeedsUser}, nil
	}
	outcome, err := refusalOutcome(ctx, catalog, row, code)
	if err != nil {
		return importpipeline.Lifecycle{}, err
	}
	return importpipeline.Decide(outcome, nil, reasons), nil
}

// SettleTargets records the lifecycle's target outcomes (DLD-086 step 3).
// Only terminal steps call it: a blocked or retrying Download keeps its
// targets pending, so they still count as in-flight holders (EVL-061).
func SettleTargets(ctx context.Context, tx *store.Tx, downloadID string, l importpipeline.Lifecycle) error {
	settled := make([]TargetSettlement, 0, len(l.Targets))
	for _, t := range l.Targets {
		if t.Target.TargetID == 0 {
			continue
		}
		s := TargetSettlement{TargetID: t.Target.TargetID}
		switch t.Result {
		case importpipeline.ResultRejected:
			s.Outcome, s.Reason = downloadtarget.OutcomeRejected, string(t.Reason)
		case importpipeline.ResultNotWanted:
			s.Outcome = downloadtarget.OutcomeNotWanted
		case importpipeline.ResultSkipped:
			s.Outcome = downloadtarget.OutcomeSkipped
		default:
			continue
		}
		settled = append(settled, s)
	}
	return SettleDownloadTargets(ctx, tx, downloadID, settled)
}

// FailedImportTargets rejects every pending target of a Download that an
// import refusal failed, with the code its detail stands for.
func FailedImportTargets(ctx context.Context, tx *store.Tx, row *ent.Download, detail string) error {
	code, ok := importpipeline.DetailCode(detail)
	if !ok {
		return nil
	}
	outcome, err := refusalOutcome(ctx, tx.Catalog, row, code)
	if err != nil {
		return err
	}
	l := importpipeline.Lifecycle{}
	for _, t := range outcome.Targets {
		l.Targets = append(l.Targets, importpipeline.TargetDecision{Target: t.Target, Result: importpipeline.ResultRejected, Reason: code})
	}
	return SettleTargets(ctx, tx, row.ID, l)
}

// finishNotWanted completes an importing Download whose targets were all
// not wanted: imported(not_an_upgrade), each target not_wanted, and a
// torrent's payload handed to the seeding manager unlinked (DLD-085).
func FinishNotWanted(ctx context.Context, tx *store.Tx, row *ent.Download, l importpipeline.Lifecycle, requester string, startSeeding func(context.Context, *store.Tx, *ent.Download) error) (*ent.Download, error) {
	updated, err := FinishImportNotWanted(ctx, tx, row.ID, row.Version)
	if err != nil {
		return nil, err
	}
	if err := SettleTargets(ctx, tx, row.ID, l); err != nil {
		return nil, err
	}
	code := l.Code
	for _, t := range l.Targets {
		if code == "" && t.Reason != "" {
			code = t.Reason
		}
	}
	if err := NotifyImportRejected(ctx, tx, updated, requester, code, l.Next); err != nil {
		return nil, err
	}
	if err := NotifyImportCompleted(ctx, tx, updated, requester, ImportStatusNotAnUpgrade); err != nil {
		return nil, err
	}
	if updated.TorrentTarget != "" {
		if err := startSeeding(ctx, tx, updated); err != nil {
			return nil, err
		}
	}
	return updated, nil
}
