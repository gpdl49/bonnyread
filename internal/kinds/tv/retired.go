package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// enqueueRetireClean schedules Clean in the Record Tx. A TV download's job
// carries no item, like client_cleanup.
func (work *DownloadAttempt) enqueueRetireClean(ctx context.Context, tx *store.Tx, plan *importing.UpgradePlan, itemID int64, downloadID string) error {
	if !plan.HasRetiredFiles() {
		return nil
	}
	_, err := work.search.enqueue(ctx, tx, workflow.Args{Action: importing.RetireCleanAction, ItemID: itemID, Target: downloadID, Owner: work.Job.Args.Owner}, 0)
	return err
}

func (work *DownloadAttempt) planUpgrade(ctx context.Context, row *ent.Download, itemSlotID int64, opID string) (*importing.UpgradePlan, importpipeline.Code, error) {
	return importing.PlanUpgrade(ctx, work.search.db, work.search.engine, func(ctx context.Context, tx *store.Tx) error {
		return work.search.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow)
	}, row, itemSlotID, opID)
}

func (work *DownloadAttempt) CleanRetired(ctx context.Context) error {
	return importing.CleanRetired(ctx, work.search.db, work.Job.Args.Target, work.complete)
}
