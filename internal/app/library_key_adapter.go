package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/jobkey"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

const ioQueue = workflow.IOQueue

var rootSlotWait = workflow.RootSlotWait

// R8b switches the reindex title callback to the movie catalogue.
func reindexTitle(ctx context.Context, catalog *ent.Client, itemID int64) (int64, bool, error) {
	id, err := catalog.Title.Query().Where(title.ItemIDEQ(itemID)).OnlyID(ctx)
	if ent.IsNotFound(err) {
		return 0, false, nil
	}
	return id, err == nil, err
}

func (work attempt) checkKeys(ctx context.Context, tx *store.Tx) error {
	return work.shared().CheckKeys(ctx, tx)
}

func (work attempt) holdRoot(ctx context.Context, rootID string) (func(), error) {
	return work.shared().HoldRoot(ctx, rootID, rootSlotWait)
}

// holdPackTitle takes the title key of a TV pack import's series or snoozes
// the job.
func (app *App) holdPackTitle(ctx context.Context, job *rivertype.JobRow, titleSlotID int64) (*jobkey.Ring, context.Context, error) {
	slot, err := app.store.Catalog.TitleSlot.Get(ctx, titleSlotID)
	if err != nil {
		return nil, ctx, err
	}
	return workflow.HoldKey(ctx, app.store, app.nodeID, job, jobkey.Title(slot.TitleID), libraryroots.KeyBusySnooze)
}

func holdRootSlot(ctx context.Context, ring *jobkey.Ring, rootID string) (func(), error) {
	return libraryroots.HoldRootSlot(ctx, ring, rootID, rootSlotWait)
}
