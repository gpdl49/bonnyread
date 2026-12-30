package movie

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (work *DownloadAttempt) checkFence(ctx context.Context, tx *store.Tx) error {
	return work.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow)
}

func (work *DownloadAttempt) planUpgrade(ctx context.Context, row *ent.Download, itemSlotID int64, opID string) (*importing.UpgradePlan, importpipeline.Code, error) {
	return importing.PlanUpgrade(ctx, work.db, work.engine, work.checkFence, row, itemSlotID, opID)
}

func (work *DownloadAttempt) placeImport(ctx context.Context, root *ent.RootFolder, library *libraryadoption.Library, effect placement.Effect) (placement.Transfer, error) {
	return importing.PlaceImport(ctx, work.db, work.stateDir, root, effect, library.CheckWrite, func(ctx context.Context, rootID string) (func(), error) {
		return work.HoldRoot(ctx, rootID, workflow.RootSlotWait)
	}, work.ports.SuppressWatch, func(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
		return work.files.Commit(ctx, effect)
	})
}

func (work *DownloadAttempt) planExtraTarget(ctx context.Context, target *ent.DownloadTarget, plan func() (string, string, error)) (*ent.DownloadTarget, error) {
	return importing.PlanExtraTarget(ctx, work.db, work.checkFence, target, plan)
}

func (work *DownloadAttempt) placeExtraTarget(ctx context.Context, row *ent.Download, target *ent.DownloadTarget, library *libraryadoption.Library, reserve int64, claims importing.DestinationClaims) (importing.TargetPlacement, error) {
	return importing.PlaceExtraTarget(ctx, work.db.Catalog,
		func(ctx context.Context, root *ent.RootFolder, effect placement.Effect) (placement.Transfer, error) {
			return work.placeImport(ctx, root, library, effect)
		}, downloads.ImportSpaceCheck(work.ports.AvailableBytes, row.SizeBytes, reserve), row, target, claims)
}

func (work *DownloadAttempt) enqueueRetireClean(ctx context.Context, tx *store.Tx, plan *importing.UpgradePlan, itemID int64, downloadID string) error {
	if !plan.HasRetiredFiles() {
		return nil
	}
	_, err := work.enqueue(ctx, tx, workflow.Args{Action: importing.RetireCleanAction, ItemID: itemID, Target: downloadID, Owner: work.Job.Args.Owner}, 0)
	return err
}

func (work *DownloadAttempt) enqueueRelease(ctx context.Context, tx *store.Tx, mode placement.Mode, action string, itemID int64, target, rootID string) error {
	if mode != placement.ModeRelease {
		return nil
	}
	_, err := work.enqueue(ctx, tx, workflow.Args{Action: action, ItemID: itemID, Target: target, Owner: work.Job.Args.Owner, RootID: rootID}, 0)
	return err
}

func (work *DownloadAttempt) enqueueMetadata(ctx context.Context, tx *store.Tx, action string, itemID int64, target, owner, rootID string) error {
	enabled, err := importing.MetadataWritingEnabled(ctx, tx)
	if err != nil || !enabled {
		return err
	}
	_, err = work.enqueue(ctx, tx, workflow.Args{Action: action, ItemID: itemID, Target: target, Owner: owner, RootID: rootID}, 0)
	return err
}
