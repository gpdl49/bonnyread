package app

import (
	"context"
	"time"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// enqueueRetireClean schedules Clean in the Record Tx. A TV download's job
// carries no item, like client_cleanup.
func (work attempt) enqueueRetireClean(ctx context.Context, tx *store.Tx, plan *importing.UpgradePlan, itemID int64, downloadID string) error {
	if !plan.HasRetiredFiles() {
		return nil
	}
	_, err := work.app.enqueue(ctx, tx, workArgs{Action: importing.RetireCleanAction, ItemID: itemID, Target: downloadID, Owner: work.job.Args.Owner}, 0)
	return err
}

func (work attempt) planUpgrade(ctx context.Context, row *ent.Download, itemSlotID int64, opID string) (*importing.UpgradePlan, importpipeline.Code, error) {
	return importing.PlanUpgrade(ctx, work.app.store, work.app.releaseParser, func(ctx context.Context, tx *store.Tx) error {
		return work.app.store.CheckFence(ctx, tx, work.fence, work.job.JobRow)
	}, row, itemSlotID, opID)
}

// R8b and R8c own the kind-specific deletion notice. It is prepared
// before deletion and published after it in this same transaction.
func recordRetired(ctx context.Context, tx *store.Tx, plan *importing.UpgradePlan, tv bool, owner int64, now time.Time) ([]importing.RetiredRecord, []int64, error) {
	return importing.RecordRetired(ctx, tx, plan, now, func(ctx context.Context, tx *store.Tx, row *ent.CatalogFile) (func() error, error) {
		return fileDeletedNotice(ctx, tx, row, tv, owner, contract.FileDeletedUpgrade)
	})
}

func (work attempt) cleanRetired(ctx context.Context) error {
	if work.job.Args.ItemID != 0 {
		// A movie root must not change meanwhile.
		work.app.rootMu.RLock()
		defer work.app.rootMu.RUnlock()
	}
	return importing.CleanRetired(ctx, work.app.store, work.job.Args.Target, work.complete)
}
