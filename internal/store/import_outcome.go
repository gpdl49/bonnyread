package store

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/downloadtarget"
)

// ImportNotAnUpgrade is the detail of a Download that imported without
// placing a file because every target was not wanted (05-downloads.md
// DLD-086 step 4).
const ImportNotAnUpgrade = "not_an_upgrade"

// TargetSettlement is one target's outcome as the download lifecycle records
// it (DLD-086 step 3). Reason is the rejection code of a rejected target.
type TargetSettlement struct {
	TargetID int64
	Outcome  downloadtarget.Outcome
	Reason   string
}

// SettleDownloadTargets records the outcomes of a Download's pending
// targets. A target that is no longer pending keeps its outcome, so a replay
// never overwrites an imported target.
func (tx *Tx) SettleDownloadTargets(ctx context.Context, downloadID string, settled []TargetSettlement) error {
	for _, s := range settled {
		update := tx.Catalog.DownloadTarget.Update().Where(downloadtarget.IDEQ(s.TargetID),
			downloadtarget.DownloadIDEQ(downloadID), downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).SetOutcome(s.Outcome)
		if s.Outcome == downloadtarget.OutcomeRejected && s.Reason != "" {
			update.SetReason(s.Reason)
		} else {
			update.ClearReason()
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// FinishImportNotWanted moves an importing Download to imported with detail
// not_an_upgrade, as a compare-and-swap on version (DLD-043, DLD-086 step 4).
// The caller settles the targets in the same Tx.
func (tx *Tx) FinishImportNotWanted(ctx context.Context, id string, version int64) (*ent.Download, error) {
	return tx.ChangeDownload(ctx, id, version, download.PhaseImporting, download.PhaseImported, func(update *ent.DownloadUpdateOne) {
		update.SetDetail(ImportNotAnUpgrade)
	})
}
