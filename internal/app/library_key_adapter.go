package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"github.com/gpdl49/bonnyread/internal/platform/store"
)

const ioQueue = workflow.IOQueue

var rootSlotWait = workflow.RootSlotWait

func (work attempt) checkKeys(ctx context.Context, tx *store.Tx) error {
	return work.shared().CheckKeys(ctx, tx)
}

func (work attempt) holdRoot(ctx context.Context, rootID string) (func(), error) {
	return work.shared().HoldRoot(ctx, rootID, rootSlotWait)
}
